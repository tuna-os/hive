<!-- ste-disable-file: This guide documents authentication and token handling; preserve security-critical conditions and exact variable names. -->
# Cloudflare Workers AI credentials

`bin/cloudflare-workers-ai-token-refresh.py` keeps a Hive-compatible env file
current from the Cloudflare `cf` CLI's saved OAuth login. By default it updates
`~/.config/hive-claude/cloudflare-ai.env`, which must be protected as mode
`0600`. The file contains `CLOUDFLARE_API_KEY` and
`CLOUDFLARE_ACCOUNT_ID`; the API key value is never printed.

On the machine that owns the `cf` login, first authenticate with `cf auth login`.
Then create the configuration directory and choose the Workers AI account:

```bash
mkdir -p ~/.config/hive-claude
chmod 700 ~/.config/hive-claude
printf 'CLOUDFLARE_ACCOUNT_ID=%s\n' 'replace-with-32-character-account-id' > ~/.config/hive-claude/cloudflare-ai.env
chmod 600 ~/.config/hive-claude/cloudflare-ai.env
python3 /path/to/hive/bin/cloudflare-workers-ai-token-refresh.py
```

Replace the example account ID before running the commands.

If the login has access to exactly one account, the account ID is filled in
automatically. With multiple accounts, set the intended ID in the env file;
the helper refuses to choose implicitly. It runs `cf auth whoami --json` to
refresh and verify the login, then reads the OAuth token from the file-backed
credential path reported by that command. The helper does not support
keyring/encrypted profiles and deliberately fails if the credential file is
not a mode-`0600` JSON file. OAuth storage is a Cloudflare CLI implementation
detail and may change; a durable Cloudflare API token is preferable.

Schedule the helper hourly with the host's service manager (for example a
systemd user timer), running as the same account that owns the `cf` login. Set
up and enable that timer on the host manually; the script itself does not
install services or create credentials. Configure Hive's Workers AI consumer
to read `CLOUDFLARE_API_KEY` and `CLOUDFLARE_ACCOUNT_ID` from this env file.
If you later add a durable token as `CLOUDFLARE_API_TOKEN`, the helper maps it
to `CLOUDFLARE_API_KEY` and stops refreshing OAuth.

The OAuth route is a workaround, not a durable credential system: it depends
on the workstation's interactive login staying refreshable, on the host
having network access, and on the refresher running before the token expires.
After a refresh failure, the old env file is left intact but its OAuth value
may expire. Prefer creating a narrowly scoped Workers AI API token in the
Cloudflare dashboard and storing it in this mode-`0600` file when available.

This helper only prepares credentials. Deploying the timer, configuring the
Workers AI model rung, and proving tool calling with a live agent launch remain
host-side operations.
