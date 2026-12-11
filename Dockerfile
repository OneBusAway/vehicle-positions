# The build stage runs on the build host's own platform and cross-compiles, so
# an arm64 image is not compiled under emulation.
FROM --platform=$BUILDPLATFORM golang:1.26.12-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY migrations ./migrations
COPY internal ./internal
COPY web ./web
COPY cmd/server ./cmd/server
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o /vehicle-positions ./cmd/server

FROM alpine:3.21
RUN apk add --no-cache ca-certificates \
    && addgroup -S vehicle-positions \
    && adduser -S -D -H -G vehicle-positions vehicle-positions
COPY --from=build /vehicle-positions /usr/local/bin/vehicle-positions
USER vehicle-positions
EXPOSE 8080
ENTRYPOINT ["vehicle-positions"]
