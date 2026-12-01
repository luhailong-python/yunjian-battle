FROM golang:1.24-alpine AS builder
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -o /out/defense_node .

FROM alpine:3.20
WORKDIR /app
COPY --from=builder /out/defense_node /app/defense_node
COPY etc/defense_node.json /app/etc/defense_node.json
EXPOSE 18081
ENTRYPOINT ["/app/defense_node", "-f", "/app/etc/defense_node.json"]
