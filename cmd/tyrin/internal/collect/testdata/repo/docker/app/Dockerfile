# syntax=docker/dockerfile:1
ARG GO_VERSION=1.24
ARG BASE=alpine
FROM golang:${GO_VERSION}-bookworm AS build
RUN go build \
    ./...
FROM ${BASE}:3.24
COPY --from=build /out /out
COPY --from=busybox:1.36 /bin/sh /bin/sh
COPY --from=0 /x /x
FROM build AS again
FROM scratch
FROM gcr.io/distroless/static-debian12:nonroot@sha256:1111111111111111111111111111111111111111111111111111111111111111
from --platform=$BUILDPLATFORM docker.io/library/debian:bookworm-slim
FROM localhost:5000/team/img:2
FROM ${UNSET}/x:1
