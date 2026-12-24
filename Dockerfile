FROM rust:1.88-bookworm AS worker
WORKDIR /build
COPY Cargo.* ./
COPY src src
RUN cargo build --release --locked

FROM golang:1.24-bookworm AS gateway
WORKDIR /build
COPY go.mod *.go demo.html ./
RUN CGO_ENABLED=0 go build -trimpath -o /gateway .

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates poppler-utils && rm -rf /var/lib/apt/lists/*
COPY --from=worker /build/target/release/relay-worker /usr/local/bin/
COPY --from=gateway /gateway /usr/local/bin/
USER 65534:65534
ENV WORKER=/usr/local/bin/relay-worker LISTEN=:8080
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/gateway"]
