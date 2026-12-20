#!/usr/bin/env python3
"""Mock ACP v1 agent over stdio, shaped like `agy acp`, for testing acp_probe.py.

Pass --auth-required (or set MOCK_ACP_AUTH_REQUIRED=1) to answer session/new
with JSON-RPC -32000 "Authentication required".
"""
import json
import os
import sys

AUTH = "--auth-required" in sys.argv or os.environ.get("MOCK_ACP_AUTH_REQUIRED") == "1"


def send(msg):
    sys.stdout.write(json.dumps(msg) + "\n")
    sys.stdout.flush()


def recv():
    line = sys.stdin.readline()
    return json.loads(line) if line else None


def reply(msg, result):
    send({"jsonrpc": "2.0", "id": msg["id"], "result": result})


def main():
    while True:
        msg = recv()
        if msg is None:
            return
        m = msg.get("method")
        if m == "initialize":
            reply(msg, {"protocolVersion": 1,
                        "agentInfo": {"name": "Antigravity ACP Server", "version": "mock"},
                        "agentCapabilities": {"loadSession": True},
                        "authToken": "MOCK-SECRET-VALUE"})
        elif m == "session/new":
            if AUTH:
                send({"jsonrpc": "2.0", "id": msg["id"],
                      "error": {"code": -32000, "message": "Authentication required"}})
                continue
            reply(msg, {"sessionId": "mock-session-1", "configOptions": [
                {"id": "model", "category": "model", "currentValue": "gemini-mock",
                 "options": [{"value": "gemini-mock", "name": "Gemini Mock"}]},
                {"id": "mode", "category": "mode", "currentValue": "default",
                 "options": [{"value": "default"}, {"value": "plan"}]},
                {"id": "thought_level", "category": "thought_level", "currentValue": "medium",
                 "options": [{"value": "low"}, {"value": "medium"}]}]})
        elif m == "session/set_mode":
            reply(msg, {})
        elif m == "session/prompt":
            sid = msg["params"]["sessionId"]
            send({"jsonrpc": "2.0", "method": "session/update", "params": {
                "sessionId": sid, "update": {
                    "sessionUpdate": "agent_message_chunk",
                    "content": {"type": "text", "text": "mock listing"}}}})
            send({"jsonrpc": "2.0", "id": 900, "method": "session/request_permission", "params": {
                "sessionId": sid, "toolCall": {"toolCallId": "t1", "title": "write file"},
                "options": [{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
                            {"optionId": "reject", "name": "Reject", "kind": "reject_once"}]}})
            while True:
                r = recv()
                if r is None:
                    return
                if r.get("id") == 900:
                    break
            reply(msg, {"stopReason": "end_turn"})
        elif m == "session/list":
            reply(msg, {"sessions": [{"sessionId": "mock-session-1", "cwd": os.getcwd()}]})
        elif "id" in msg:
            send({"jsonrpc": "2.0", "id": msg["id"],
                  "error": {"code": -32601, "message": "method not found"}})


if __name__ == "__main__":
    main()
