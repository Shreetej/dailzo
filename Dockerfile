# ── assist model ─────────────────────────────────────────────────────────────
# Trdin Assist matches customer messages by meaning with IBM Granite Embedding
# Multilingual R2 (311M, int8 ONNX, Apache-2.0) on ONNX Runtime. Every file is
# pinned and checked by SHA-256. ONNX Runtime's library comes from its
# official PyPI wheel (Microsoft's GitHub releases are no longer available).
FROM debian:bookworm-slim AS assist
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl unzip \
 && rm -rf /var/lib/apt/lists/*
WORKDIR /assist
ARG MODEL_REPO=https://huggingface.co/ibm-granite/granite-embedding-311m-multilingual-r2/resolve/44399559930365213510b1ee2eb15ded83374f0e
ARG ORT_WHEEL=https://files.pythonhosted.org/packages/a3/81/55845186c20cba59f614991f4065dea148e48eeb9749893768c85ce64327/onnxruntime-1.32.0-cp312-cp312-manylinux_2_28_x86_64.whl
ARG TOKENIZERS=https://github.com/daulet/tokenizers/releases/download/v1.27.0/libtokenizers.linux-amd64.tar.gz
RUN mkdir -p model lib \
 && curl -fsSL -o model/model.onnx "$MODEL_REPO/onnx/model_quint8_avx2.onnx" \
 && curl -fsSL -o model/tokenizer.json "$MODEL_REPO/tokenizer.json" \
 && curl -fsSL -o ort.whl "$ORT_WHEEL" \
 && curl -fsSL -o tokenizers.tgz "$TOKENIZERS" \
 && echo "f1fdd44e7e1ac51f12ab7957c7bd092e064d596c288513bf9d326842f669edee  model/model.onnx" > sums \
 && echo "0087c868b33bad550a78a08d19798cfd7f713cde4f020803b8f51f405503e15f  model/tokenizer.json" >> sums \
 && echo "99e1074c4b2197accd5073052a465361be17b89c093b8ffb6e6bd8f986c52df8  ort.whl" >> sums \
 && echo "72556cdca798dd4ea7cdaba308e5f0d68a8cb93b67c96edf485b7a0edd7b07f4  tokenizers.tgz" >> sums \
 && sha256sum -c sums \
 && unzip -j ort.whl 'onnxruntime/capi/libonnxruntime.so.1.32.0' -d lib \
 && mv lib/libonnxruntime.so.1.32.0 lib/libonnxruntime.so \
 && tar -xzf tokenizers.tgz -C lib libtokenizers.a \
 && rm ort.whl tokenizers.tgz sums

# ── build ────────────────────────────────────────────────────────────────────
FROM golang:1.24-bookworm AS build
WORKDIR /src

# Dependencies first, so a code-only change doesn't re-download the module
# cache on every deploy.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
COPY --from=assist /assist/lib/libtokenizers.a /usr/local/lib/
# The server needs cgo for the assist model (tokenizer linked in statically,
# ONNX Runtime loaded at start). The migrator stays a static binary.
RUN CGO_ENABLED=1 GOOS=linux CGO_LDFLAGS="-L/usr/local/lib" \
    go build -tags assistmodel -trimpath -ldflags="-s -w" -o /out/server . \
 && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate

# ── runtime ──────────────────────────────────────────────────────────────────
FROM debian:bookworm-slim
# ca-certificates: outbound TLS (SMTP, payment gateways). tzdata: order
# timestamps and operating hours are local-time sensitive.
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/* \
 && useradd -m -u 10001 dailzo
WORKDIR /app

COPY --from=build /out/server /out/migrate /app/
COPY --from=assist /assist/model /app/assist-model
COPY --from=assist /assist/lib/libonnxruntime.so /app/lib/libonnxruntime.so
ENV ASSIST_MODEL_DIR=/app/assist-model \
    ONNXRUNTIME_LIB=/app/lib/libonnxruntime.so
# cmd/migrate reads migrations/ relative to the working directory, so the SQL
# ships with the image rather than being fetched at deploy time.
COPY migrations /app/migrations
COPY docker-entrypoint.sh /app/docker-entrypoint.sh
RUN chmod +x /app/docker-entrypoint.sh

USER dailzo
EXPOSE 3000
ENTRYPOINT ["/app/docker-entrypoint.sh"]
