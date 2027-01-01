# syntax=docker/dockerfile:1
# Game server image: gateway, exchanges, world and bots in one process.

FROM golang:1.27.1-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/monsoon ./cmd/monsoon

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/monsoon /monsoon
USER nonroot:nonroot
# Inside the container the server must listen on every interface; Fly's
# proxy terminates TLS in front of it.
ENV MONSOON_ADDR=0.0.0.0:8080
EXPOSE 8080
ENTRYPOINT ["/monsoon"]
