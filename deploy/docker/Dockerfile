# syntax=docker/dockerfile:1
FROM golang:1.27.4 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=0.0.1
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X github.com/huu-quyet/onemem/internal/platform/version.Version=${VERSION}" \
    -o /out/onemem ./cmd/onemem

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/onemem /usr/local/bin/onemem
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/onemem"]
CMD ["serve"]
