ARG GO_IMAGE=golang:1.27.5-alpine3.25
ARG API_BASE_IMAGE=alpine:3.25
FROM ${GO_IMAGE} AS build
ARG GOPROXY=https://proxy.golang.org,direct
WORKDIR /src
ENV GOTOOLCHAIN=local CGO_ENABLED=0
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -mod=readonly -trimpath -ldflags='-s -w' -o /out/flashsale ./cmd/api

FROM ${API_BASE_IMAGE}
COPY --from=build /out/flashsale /usr/local/bin/flashsale
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/flashsale"]
