FROM public.ecr.aws/docker/library/golang:1.25-alpine AS builder
ARG GOPROXY=https://goproxy.cn,direct
ARG BUILD_SHA
ENV GOPROXY=${GOPROXY}
RUN printf '%s\n' "${BUILD_SHA}" | grep -Eq '^[0-9a-f]{40}$' \
  || (echo 'BUILD_SHA must be the canonical 40-character lowercase Git commit SHA' >&2; exit 1)
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build \
  -ldflags "-X github.com/tokenplatform/gateway/internal/buildinfo.CommitSHA=${BUILD_SHA}" \
  -o /gateway ./cmd/gateway
RUN test "$(/gateway --build-sha)" = "${BUILD_SHA}"

FROM public.ecr.aws/docker/library/alpine:3.20
ARG GATEWAY_CONFIG_FILE=config/gateway.yaml
ARG BUILD_SHA
LABEL org.opencontainers.image.revision="${BUILD_SHA}"
RUN apk add --no-cache ca-certificates wget
COPY --from=builder /gateway /gateway
COPY ${GATEWAY_CONFIG_FILE} /config/gateway.yaml
EXPOSE 80 8081
HEALTHCHECK --interval=15s --timeout=5s --start-period=20s --retries=3 \
  CMD wget -qO- http://localhost:80/live || exit 1
ENTRYPOINT ["/gateway"]
