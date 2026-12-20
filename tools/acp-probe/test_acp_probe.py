import json
import os
import shlex
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import acp_probe  # noqa: E402

MOCK = f"{shlex.quote(sys.executable)} {shlex.quote(os.path.join(HERE, 'mock_acp_agent.py'))}"


def probe(cmd, *extra):
    d = tempfile.mkdtemp()
    out = os.path.join(d, "out.json")
    code = acp_probe.main(["--agy-cmd", cmd, "--cwd", d, "--out", out, "--timeout", "20", *extra])
    data = json.load(open(out)) if os.path.exists(out) else None
    return code, data, out


class ProbeTest(unittest.TestCase):
    def test_happy_run(self):
        code, data, out = probe(MOCK, "--list-sessions")
        self.assertEqual(code, 0)
        self.assertTrue(data["ok"])
        for ph in ("initialize", "session/new", "session/set_mode", "session/prompt", "session/list"):
            self.assertTrue(data["phases"][ph]["ok"], ph)
        self.assertEqual(data["stopReason"], "end_turn")
        self.assertIn({"kind": "agent_message_chunk", "text": "mock listing"}, data["updates"])
        self.assertEqual(data["permissions"][0]["answered"], "reject_once")
        opts = data["session_options"]
        self.assertEqual(opts["model"]["current"], "gemini-mock")
        self.assertIn("mode", opts)
        self.assertIn("thought_level", opts)
        self.assertNotIn("MOCK-SECRET-VALUE", open(out).read())

    def test_allow_permissions(self):
        code, data, _ = probe(MOCK, "--allow-permissions")
        self.assertEqual(code, 0)
        self.assertEqual(data["permissions"][0]["answered"], "allow_once")

    def test_auth_required(self):
        code, data, _ = probe(MOCK + " --auth-required")
        self.assertEqual(code, 3)
        self.assertFalse(data["ok"])

    def test_missing_binary(self):
        code, data, _ = probe("definitely-not-a-real-agy-binary acp")
        self.assertEqual(code, 2)
        self.assertIsNone(data)

    def test_redact(self):
        self.assertEqual(acp_probe.redact({"a": 1, "apiKey": 2, "n": [{"Cookie": 3, "ok": 4}]}),
                         {"a": 1, "n": [{"ok": 4}]})


if __name__ == "__main__":
    unittest.main()
