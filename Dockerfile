# syntax=docker/dockerfile:1
# SPDX-License-Identifier: GPL-3.0-or-later
FROM node:24-alpine AS ui
WORKDIR /build/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN --mount=type=cache,id=gm-chronicler-build-counter,target=/build/web/.build-counter,sharing=locked \
    GM_CHRONICLER_BUILD_COUNTER=/build/web/.build-counter/serial npm run build

FROM golang:1.26-bookworm AS build
WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY internal/ ./internal/
COPY --from=ui /build/web/dist ./web/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/gm-chronicler .

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata poppler-utils && rm -rf /var/lib/apt/lists/* && groupadd -g 10001 chronicler && useradd -u 10001 -g 10001 -M -s /usr/sbin/nologin chronicler && mkdir /state /config /vault && chown 10001:10001 /state /config /vault
COPY --from=build /out/gm-chronicler /usr/local/bin/gm-chronicler
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/gm-chronicler"]
