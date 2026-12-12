import json, urllib.request
req = urllib.request.Request("http://gate:8080/v1/messages", data=json.dumps({"model":"claude-haiku-5-5","max_tokens":10,"messages":[{"role":"user","content":"Say OK."}]}).encode(),
    headers={"content-type":"application/json","anthropic-version":"2023-06-01","x-api-key":"placeholder"})
try:
    r = urllib.request.urlopen(req, timeout=30); print(r.status, r.read()[:200])
except Exception as e:
    print("ERR", e, getattr(e, "read", lambda: b"")()[:300])
