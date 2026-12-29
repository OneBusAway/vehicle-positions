# The vehicle simulator, for the demo stack in docker-compose.demo.yml. The
# build context is the repository root.
FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal/model ./internal/model
COPY internal/rider ./internal/rider
COPY cmd/simulator ./cmd/simulator
RUN CGO_ENABLED=0 go build -o /simulator ./cmd/simulator

FROM alpine:3.25
COPY --from=build /simulator /usr/local/bin/simulator
ENTRYPOINT ["simulator"]
