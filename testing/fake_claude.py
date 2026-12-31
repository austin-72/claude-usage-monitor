#!/usr/bin/env python3
"""Stand-in for the Claude Code program, used only by the poller tests."""
import json, os, sys, time

mode = os.environ.get("FAKE_CLAUDE_MODE", "ok")

if sys.argv[1:3] == ["auth", "status"]:
    out = mode in ("signedout", "odd")
    end = time.time() + float(os.environ.get("FAKE_LOGIN_DAYS", "24")) * 86400
    iso = time.strftime("%Y-%m-%dT%H:%M:%S.000Z", time.gmtime(end))
    print(json.dumps({"loggedIn": not out, "authMethod": "none" if out else "claude.ai", "loginExpiresAt": None if out else iso}))
    sys.exit(1 if out else 0)

if "/usage" in sys.argv:
    print(json.dumps({"num_turns": 0, "total_cost_usd": 0, "local_command": "usage",
                      "result": "Current session: 9% used · resets 3pm\nCurrent week (all models): 41% used · resets Nov 7, 4pm"}))
    sys.exit(0)

print(json.dumps({"type": "system", "subtype": "init", "session_id": "x"}), flush=True)
for line in sys.stdin:
    req = json.loads(line)
    if req.get("type") != "control_request":
        continue
    rid = req["request_id"]
    if mode == "model":
        print(json.dumps({"type": "assistant", "message": {"content": []}}), flush=True)
    elif mode in ("signedout", "ended"):
        print(json.dumps({"type": "control_response", "response": {"subtype": "success", "request_id": rid, "response": {
            "session": {"total_cost_usd": 0, "model_usage": {}}, "subscription_type": None,
            "rate_limits_available": False, "rate_limits": None, "behaviors": None}}}), flush=True)
    elif mode == "old":
        print(json.dumps({"type": "control_response", "response": {"subtype": "error", "request_id": rid, "error": "Unsupported control request subtype: get_usage"}}), flush=True)
    else:
        print(json.dumps({"type": "control_response", "response": {"subtype": "success", "request_id": rid, "response": {
            "session": {"total_cost_usd": 0, "model_usage": {}},
            "subscription_type": "max", "rate_limits_available": True,
            "rate_limits": {"five_hour": {"utilization": 17, "resets_at": "2030-01-01T00:00:00Z"},
                            "seven_day": {"utilization": 62, "resets_at": "2030-01-05T22:00:00Z"}},
            "behaviors": None}}}), flush=True)
