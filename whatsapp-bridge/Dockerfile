FROM golang:1.27-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=1 go build -ldflags="-s -w" -o /out/whatsapp-bridge .

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/*
# Mesmo layout do repositorio: o servidor MCP le ../whatsapp-bridge/store/messages.db
WORKDIR /app/whatsapp-bridge
COPY --from=build /out/whatsapp-bridge /usr/local/bin/whatsapp-bridge
VOLUME /app/whatsapp-bridge/store
EXPOSE 8080
CMD ["whatsapp-bridge"]
