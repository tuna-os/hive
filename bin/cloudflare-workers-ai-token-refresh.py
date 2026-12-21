#!/usr/bin/env python3
"""Refresh a file-backed cf OAuth token into Hive's Workers AI env file."""

import argparse
import json
import os
import re
import stat
import subprocess
import sys
import tempfile
from pathlib import Path


ACCOUNT_ID_PATTERN = re.compile(r"^[0-9a-fA-F]{32}$")
TOKEN_PATTERN = re.compile(r"^[A-Za-z0-9._~+/-]+=*$")
MANAGED_KEYS = (
    "CLOUDFLARE_ACCOUNT_ID",
    "CLOUDFLARE_API_KEY",
    "CLOUDFLARE_API_TOKEN",
)


class RefreshError(Exception):
    """A safe, user-facing refresh failure."""


def read_config(path):
    try:
        config_stat = path.lstat()
    except FileNotFoundError:
        return [], {}
    if stat.S_ISLNK(config_stat.st_mode):
        raise RefreshError(f"refusing to read a symlink config file: {path}")
    if not stat.S_ISREG(config_stat.st_mode):
        raise RefreshError(f"config path is not a regular file: {path}")
    try:
        fd = os.open(
            path,
            os.O_RDONLY | os.O_NONBLOCK | getattr(os, "O_NOFOLLOW", 0),
        )
    except OSError as error:
        raise RefreshError(f"cannot safely open config file {path}: {error.strerror}") from None
    with os.fdopen(fd, "r", encoding="utf-8") as config_file:
        file_stat = os.fstat(config_file.fileno())
        if not stat.S_ISREG(file_stat.st_mode):
            raise RefreshError(f"config path is not a regular file: {path}")
        if stat.S_IMODE(file_stat.st_mode) & 0o077:
            raise RefreshError(f"config file must be mode 0600: {path}")
        lines = config_file.read().splitlines()

    values = {}
    for line in lines:
        for key in MANAGED_KEYS:
            if line.startswith(f"{key}="):
                if key in values:
                    raise RefreshError(f"config file contains duplicate {key} entries")
                values[key] = line[len(key) + 1 :]
    return lines, values


def discover_oauth_credentials(cf_command):
    env = os.environ.copy()
    env.pop("CLOUDFLARE_API_TOKEN", None)
    env.pop("CF_API_TOKEN", None)
    try:
        result = subprocess.run(
            [cf_command, "auth", "whoami", "--json"],
            check=False,
            capture_output=True,
            text=True,
            env=env,
        )
    except OSError as error:
        raise RefreshError(f"could not run {cf_command}: {error.strerror}") from None
    if result.returncode != 0:
        raise RefreshError("cf auth whoami failed; the saved OAuth login may need attention")
    try:
        identity = json.loads(result.stdout)
    except json.JSONDecodeError:
        raise RefreshError("cf auth whoami did not return valid JSON") from None
    if not isinstance(identity, dict) or identity.get("authenticated") is not True:
        raise RefreshError("cf auth whoami did not confirm an authenticated session")

    source = identity.get("authSource")
    prefix = "OAuth token from "
    if not isinstance(source, str) or not source.startswith(prefix):
        raise RefreshError("cf is not using a stored OAuth login; configure an API token or log in with cf")
    credentials_path = Path(source[len(prefix) :])
    if not credentials_path.is_absolute():
        raise RefreshError("cf reported a non-absolute OAuth credential path")
    try:
        fd = os.open(
            credentials_path,
            os.O_RDONLY | os.O_NONBLOCK | getattr(os, "O_NOFOLLOW", 0),
        )
    except OSError as error:
        raise RefreshError(f"cannot safely read cf credentials at {credentials_path}: {error.strerror}") from None
    with os.fdopen(fd, "r", encoding="utf-8") as credentials_file:
        credentials_stat = os.fstat(credentials_file.fileno())
        if not stat.S_ISREG(credentials_stat.st_mode):
            raise RefreshError("cf OAuth credentials are not stored in a regular file")
        if stat.S_IMODE(credentials_stat.st_mode) & 0o077:
            raise RefreshError("cf OAuth credential file must be mode 0600")
        try:
            credentials = json.load(credentials_file)
        except json.JSONDecodeError:
            raise RefreshError(
                "cf OAuth credential file is not JSON; only file-backed cf profiles are supported"
            ) from None
    token = credentials.get("oauth_token") if isinstance(credentials, dict) else None
    if not isinstance(token, str) or not TOKEN_PATTERN.fullmatch(token):
        raise RefreshError("cf OAuth credential file contains no usable oauth_token")

    accounts = identity.get("accounts")
    if not isinstance(accounts, list):
        raise RefreshError("cf auth whoami did not return an account list")
    account_ids = {
        account.get("id")
        for account in accounts
        if isinstance(account, dict)
        and isinstance(account.get("id"), str)
        and ACCOUNT_ID_PATTERN.fullmatch(account["id"])
    }
    return token, account_ids


def write_config(path, lines, account_id, token):
    updated = []
    seen = set()
    for line in lines:
        key = line.partition("=")[0]
        if key == "CLOUDFLARE_API_KEY":
            updated.append(f"CLOUDFLARE_API_KEY={token}")
            seen.add(key)
        elif key == "CLOUDFLARE_ACCOUNT_ID":
            updated.append(f"CLOUDFLARE_ACCOUNT_ID={account_id}")
            seen.add(key)
        else:
            updated.append(line)
    if "CLOUDFLARE_ACCOUNT_ID" not in seen:
        updated.append(f"CLOUDFLARE_ACCOUNT_ID={account_id}")
    if "CLOUDFLARE_API_KEY" not in seen:
        updated.append(f"CLOUDFLARE_API_KEY={token}")

    parent = path.parent
    parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    if parent.is_symlink() or not parent.is_dir():
        raise RefreshError(f"config directory must be a real directory: {parent}")
    os.chmod(parent, 0o700)
    if path.is_symlink():
        raise RefreshError(f"refusing to replace a symlink config file: {path}")
    if path.exists() and not path.is_file():
        raise RefreshError(f"config path is not a regular file: {path}")

    content = "\n".join(updated) + "\n"
    fd, temporary = tempfile.mkstemp(prefix=".cloudflare-ai.", dir=parent)
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as config_file:
            config_file.write(content)
            config_file.flush()
            os.fsync(config_file.fileno())
        os.replace(temporary, path)
        directory_fd = os.open(parent, os.O_RDONLY)
        try:
            os.fsync(directory_fd)
        finally:
            os.close(directory_fd)
    except BaseException:
        try:
            os.unlink(temporary)
        except FileNotFoundError:
            pass
        raise


def refresh(config_path, cf_command):
    lines, values = read_config(config_path)
    configured_account = values.get("CLOUDFLARE_ACCOUNT_ID") or os.environ.get(
        "CLOUDFLARE_ACCOUNT_ID", ""
    )
    if configured_account and not ACCOUNT_ID_PATTERN.fullmatch(configured_account):
        raise RefreshError("CLOUDFLARE_ACCOUNT_ID must be a 32-character hexadecimal account ID")

    durable_token = values.get("CLOUDFLARE_API_TOKEN") or os.environ.get(
        "CLOUDFLARE_API_TOKEN", ""
    )
    if durable_token:
        if not TOKEN_PATTERN.fullmatch(durable_token):
            raise RefreshError("CLOUDFLARE_API_TOKEN contains characters unsafe for an env file")
        if not configured_account:
            raise RefreshError("set CLOUDFLARE_ACCOUNT_ID before using CLOUDFLARE_API_TOKEN")
        token = durable_token
        account_id = configured_account
    else:
        token, account_ids = discover_oauth_credentials(cf_command)
        if configured_account:
            if configured_account not in account_ids:
                raise RefreshError("configured CLOUDFLARE_ACCOUNT_ID is not accessible to the cf login")
            account_id = configured_account
        elif len(account_ids) == 1:
            account_id = next(iter(account_ids))
        else:
            raise RefreshError(
                "set CLOUDFLARE_ACCOUNT_ID in the config file; "
                "cf login has zero or multiple accessible accounts"
            )

    write_config(config_path, lines, account_id, token)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--config",
        type=Path,
        default=Path.home() / ".config" / "hive-claude" / "cloudflare-ai.env",
        help="env file to refresh (default: ~/.config/hive-claude/cloudflare-ai.env)",
    )
    parser.add_argument("--cf-command", default="cf", help="Cloudflare CLI executable (default: cf)")
    args = parser.parse_args()

    try:
        refresh(args.config.expanduser(), args.cf_command)
    except (RefreshError, OSError) as error:
        print(f"cloudflare-workers-ai-token-refresh: {error}", file=sys.stderr)
        return 1
    print(f"Updated Cloudflare Workers AI credentials in {args.config.expanduser()}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
