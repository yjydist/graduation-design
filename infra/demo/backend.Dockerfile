FROM --platform=$BUILDPLATFORM golang:1.27.3-alpine@sha256:fa3d596898d9f126af7c01d14ee7597bab3f39cccf392ef36b69fe77cd681f18 AS build
ARG TARGETARCH
ARG TARGETOS
WORKDIR /src
COPY protocol/go.mod protocol/go.sum ./protocol/
COPY framework/go.mod framework/go.sum ./framework/
COPY apps/procurement/go.mod apps/procurement/go.sum ./apps/procurement/
WORKDIR /src/apps/procurement
ENV GOWORK=off CGO_ENABLED=0
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY protocol /src/protocol
COPY framework /src/framework
COPY apps/procurement /src/apps/procurement
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o /out/procurement-node ./cmd/procurement-node

FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/procurement-node /usr/local/bin/procurement-node
EXPOSE 8080 8081
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/procurement-node"]
