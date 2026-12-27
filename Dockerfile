# syntax=docker/dockerfile:1
FROM golang:1.24-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/fuckgpt-go .

FROM debian:bookworm-slim
WORKDIR /app
COPY --from=build /out/fuckgpt-go /app/fuckgpt-go
COPY web/static /app/web/static
ENV APP_ROOT=/app
EXPOSE 8000
ENTRYPOINT ["/app/fuckgpt-go"]
CMD ["--host", "0.0.0.0", "--port", "8000"]
