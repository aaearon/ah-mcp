# syntax=docker/dockerfile:1
FROM golang:1.27-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-X main.version=docker -s -w" -o /out/ah-mcp .

FROM gcr.io/distroless/static:latest
COPY --from=builder /out/ah-mcp /ah-mcp
EXPOSE 3000 9876
ENTRYPOINT ["/ah-mcp", "--transport", "streamable-http"]
