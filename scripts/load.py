"""Run against a freshly started local server with its default quota."""
import json
import os
import time
import urllib.request
from concurrent.futures import ThreadPoolExecutor

payload = json.dumps([dict(message="call ops@example.org", tokens=42, latency_ms=20)] * 100).encode()
headers = {"Authorization": "Bearer " + os.environ["API_KEY"], "Content-Type": "application/json"}


def send(_):
    start = time.perf_counter()
    request = urllib.request.Request("http://127.0.0.1:8080/events", payload, headers)
    with urllib.request.urlopen(request, timeout=15) as response:
        rows = json.load(response)
        if len(rows) != 100 or any(r["message"] != "call [EMAIL]" for r in rows):
            raise RuntimeError("unexpected response")
    return 1000 * (time.perf_counter() - start)


if __name__ == "__main__":
    start = time.perf_counter()
    with ThreadPoolExecutor(max_workers=4) as pool:
        times = sorted(pool.map(send, range(48)))
    elapsed = time.perf_counter() - start
    print(f"48 requests, 4 clients, {elapsed:.3f} s, {48/elapsed:.2f} requests/s, "
          f"{4800/elapsed:.1f} events/s, p50 {times[23]:.2f} ms, p95 {times[45]:.2f} ms")
