# The image for hagos-connect. Build it from the repo's root:
#
#   docker build -f cmd/hagos-connect/Dockerfile -t hagos-connect .
#
# /data has the config, the two secrets and the database (docs/connect-server.md).
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /hagos-connect ./cmd/hagos-connect

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /hagos-connect /hagos-connect
EXPOSE 8080
ENTRYPOINT ["/hagos-connect", "-config", "/data/connect.toml"]
