# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM node:24-slim AS web
WORKDIR /src/web
RUN npm install --global pnpm@12.30.1
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY web ./
COPY sdk/typescript/src/schema.ts /src/sdk/typescript/src/schema.ts
RUN pnpm build

FROM golang:1.27.5 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/internal/adapter/webui/dist internal/adapter/webui/dist
ARG VERSION=0.0.1
RUN CGO_ENABLED=0 go build -trimpath -tags ui \
    -ldflags "-s -w -X github.com/huu-quyet/onemem/internal/platform/version.Version=${VERSION}" \
    -o /out/onemem ./cmd/onemem

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/onemem /usr/local/bin/onemem
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/onemem"]
CMD ["serve"]
