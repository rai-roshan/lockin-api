# First, because deploy/build.sh takes everything above the Go stage and adds a binary compiled on the Mac.
FROM debian:bookworm-slim AS runtime
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/lockin-api"]

FROM golang:1.26-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -o /out/lockin-api ./cmd/api

FROM runtime
COPY --from=build /out/lockin-api /usr/local/bin/lockin-api
