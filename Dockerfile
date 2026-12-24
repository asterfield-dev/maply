# SPDX-License-Identifier: Apache-2.0
# Both bases are pinned by digest as well as tag, so a tag moved upstream
# never slips into a release; Dependabot moves the pair together.
FROM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=dev
ARG COMMIT=none
ARG DATE=unknown

RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}" \
    -o /out/maply ./cmd/maply

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

# ffmpeg encodes the animated posts; without it they go out as photos.
RUN apk add --no-cache ca-certificates tzdata ffmpeg \
    && adduser -D -H -u 10001 maply

WORKDIR /app

# Migrations are embedded in the binary; there is nothing else to copy.
COPY --from=build /out/maply /app/maply

# docker inspect answers which build is running without starting it.
ARG VERSION=dev
ARG COMMIT=none
LABEL org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}" \
      org.opencontainers.image.source="https://github.com/asterfield-dev/maply"
USER maply

EXPOSE 8080

ENTRYPOINT ["/app/maply"]
