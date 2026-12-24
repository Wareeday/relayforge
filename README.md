# RelayForge

A local Go and Rust portfolio project for AI operations. Inspect a slow model request, search a document collection, or pass JSON between Python and JavaScript workflow steps.

## Start the interactive demo

Run this from the repository root with Docker Compose v2.

```sh
docker compose up --build
```

Open [the local console](http://127.0.0.1:8080). The preview fills in the public demo key. If you set API_KEY yourself, replace it in the console.

1. Click **Mask and analyze**. The sample email becomes `[EMAIL]` and the 6,400 ms request triggers an anomaly.
2. Click **View totals** to see aggregate tokens and anomalies.
3. Click **Index policy**, then **Ask**. Edit the policy and reindex it to see the answer change.

Stop with `docker compose down`. All documents and counters live in memory. The preview deliberately has no Docker socket or runtime access. Use the native setup below for executable workflows. Keep this demo on a local machine with synthetic data.

## Architecture

```mermaid
flowchart TD
    Client["Browser or webhook"] --> Go["Go HTTP gateway"]
    Go --> Guard["Bearer key, quota and concurrency checks"]
    Guard --> Workflow["Go workflow coordinator"]
    Guard --> Logs["Go event batches"]
    Guard --> Docs["Go document ingestion"]
    Docs --> PDF["Poppler PDF extraction"]
    PDF --> Bridge
    Docs --> Bridge
    Logs --> Bridge
    Workflow --> Bridge["JSON over stdin and stdout"]
    Bridge --> Rust["Rust worker process"]
    Rust --> Container["Docker job per step"]
    Rust --> Mask["Masking and anomaly rules"]
    Rust --> Search["Chunk vectors and cosine scores"]
    Container --> Result["Go response handler"]
    Mask --> Result
    Search --> Result
    Result --> Store["In-memory index and counters"]
    Result --> Model["Optional Ollama generation"]
```

Go starts a Rust process for each operation. The operation name is an argument, input is a JSON value on stdin, and stdout carries a single JSON result. Process startup and copying the search index cost time. This design keeps the language boundary inspectable and allows either binary to be tested independently.

### 1. Agent gateway and sandbox

The gateway accepts one to four ordered steps. Each script reads JSON from standard input and prints exactly one JSON value for the next step. The Rust runner requests a fresh Docker container with networking disabled, a read-only filesystem, a non-root user, dropped capabilities, 128 MiB memory, half a CPU, a 32-process limit and a five-second deadline. Output is limited to 16 KiB. The runner never falls back to executing scripts directly on the host.

Use Linux, Go 1.24, Rust 1.85 or newer, Docker with a running daemon, and Poppler utilities for PDFs. Use a disposable development environment for execution.

```sh
docker pull python:3.12-alpine
docker pull node:22-alpine
cargo build --release --locked
go build -o relayforge .
export API_KEY="$(openssl rand -hex 24)"
LIVE_DOCKER=1 go test -v -run TestSandbox
./relayforge
```

Open the console and enter the key from your shell. **Run workflow** passes 20 through a Python increment and JavaScript doubling step. Expected output is 42. Stop the Compose preview before starting the native gateway on the same port.

### 2. LLM telemetry

Multiple producers can submit batches of 1–1,000 events. Rust masks common email, IPv4, telephone and bearer-token patterns in messages. More than 8,192 tokens or latency above 5,000 ms flags an event. The response contains the cleaned events. Go retains only counters. Pattern matching can miss sensitive data or over-mask ordinary numbers. This single-node demo does not include a distributed queue, durable storage or cross-replica aggregation.

### 3. Local document retrieval and generation

The webhook accepts text, Markdown or a base64 PDF. Poppler extracts the first 30 pages of text PDFs. Scans require external OCR. The concurrent fetcher reads up to eight operator-configured HTTPS text or Markdown URLs, with redirects disabled. Set SOURCES before starting the server using a JSON object mapping document IDs to trusted URLs. For example, use `{"guide":"https://example.org/guide.md"}` with your own real endpoint. POST to /crawl to refresh them.

Rust splits documents into 168-word chunks with 24 words of overlap. It lowercases alphanumeric tokens, computes normalized sparse term-frequency vectors and ranks by cosine similarity. This lexical baseline can miss synonyms. Each citation includes the source ID, word offset, excerpt and score. Reusing an ID replaces its previous content.

By default /ask returns the highest-ranked excerpt and up to four citations. To generate an answer, set OLLAMA_MODEL to a model already installed in a running Ollama instance. The native default URL is http://127.0.0.1:11434. Compose uses host.docker.internal and requires a reachable endpoint. Override OLLAMA_URL if needed. Retrieved passages and the question go to that endpoint. Use a trusted local service and check generated answers against the excerpts.

## API examples

For the default Compose preview, run the following in a second shell. Keep your generated key instead if using native mode.

```sh
export API_KEY=relayforge-local-preview-only
base=http://127.0.0.1:8080
post() {
  curl -fsS "$base/$1" -H "Authorization: Bearer $API_KEY" \
    -H 'Content-Type: application/json' --data-binary "$2"
}
post events '[{"message":"Contact ops@example.org","tokens":320,"latency_ms":6400}]'
post documents '{"id":"policy","text":"Refunds take five business days."}'
post ask '{"query":"How long do refunds take?"}'
curl -fsS "$base/stats" -H "Authorization: Bearer $API_KEY"
```

For a PDF in the current directory, use the same base URL and key.

```sh
python3 -c 'import json,base64; print(json.dumps({"id":"manual","pdf":base64.b64encode(open("manual.pdf","rb").read()).decode()}))' |
  curl -fsS "$base/documents" -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' --data-binary @-
```

Native workflow example using the same post function and your native key.

```sh
post workflow '{"input":20,"steps":[{"language":"python","code":"import sys,json; print(json.load(sys.stdin)+1)"},{"language":"javascript","code":"console.log(JSON.parse(require(\"fs\").readFileSync(0,\"utf8\"))*2)"}]}'
```

GET /health is an unauthenticated liveness probe. The API accepts up to 60 requests per fixed minute and four in flight across the service. JSON body size is capped at 2 MiB. Documents are limited to 256 KiB extracted text each, 128 IDs and 8 MiB of encoded index data. HTTP 429 indicates quota exhaustion, 503 indicates saturation, and 502 indicates an execution or upstream failure.

## Measured performance

Linux amd64, AMD EPYC 7763 virtualized environment, Go 1.24.4, Rust 1.85.1 release build. The gateway ran natively. Results include Go-to-Rust process startup.

| Workload | Measured result |
| --- | --- |
| HTTP telemetry, 4 clients, 48 requests with 100 events each | 68.34 requests/s, 6,834 events/s |
| HTTP latency over that 0.702-second burst | p50 54.47 ms, p95 79.56 ms |
| Serial Go handler, 100 events per call, median of 3 runs | 3,824 events/s |
| Serial search, one 3,000-word document, median of 3 runs | 73.07 queries/s |

The short HTTP burst fits inside the default quota. Sustained traffic is limited to 60 requests per minute per instance. Handler benchmarks reset the quota between calls, use an in-process HTTP recorder and exclude model generation. Go allocation counts exclude the Rust process. Results vary with host load. No sandbox throughput or production capacity claim is implied.

[HTTP output](benchmarks/http.txt) · [Go benchmark output](benchmarks/go.txt)

## Reproduce checks

```sh
cargo fmt --check
cargo test --locked
cargo build --release --locked
go vet ./...
go test -v ./...
go test -count=3 -run '^$' -bench . -benchtime=2s -benchmem
# With a freshly started server and API_KEY exported in this shell
python3 scripts/load.py
```

The test suite uses a local HTTPS fixture, a simulated generation endpoint and a workflow handoff fixture. The live sandbox test requires LIVE_DOCKER=1 and both images. GitHub Actions also runs the race detector, sandbox test and Compose smoke test.

## Deployment boundaries

This is a single-user engineering demo. Anyone with the native key can submit code. Treat the Docker daemon as privileged. Use trusted examples only, avoid exposing the service publicly, and never mount the host socket into the preview. Container limits alone are insufficient for hostile workloads. Before multi-tenant use, isolate execution on dedicated infrastructure, add independent job cleanup, review PDF processing, add per-tenant access controls and test failure recovery.
