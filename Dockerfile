# syntax=docker/dockerfile:1

# The UI and Go stages run on the build machine's own architecture, and Go
# cross-compiles for the target, so building for another one stays fast.
# The ffsubsync and runtime stages run on the target's, emulated when
# building for another one: there, pip only unpacks wheels, and apk installs
# ffmpeg.

FROM --platform=$BUILDPLATFORM node:26-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ cmd/
COPY internal/ internal/
COPY web/embed.go web/
COPY --from=web /src/web/dist web/dist
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/syncharr ./cmd/syncharr \
    && mkdir /out/data

# ffsubsync, at the versions requirements.txt pins and hashes, in a venv
# that the runtime stage, on the same Python image, copies whole.
FROM python:3.14-alpine3.24 AS ffsubsync
COPY requirements.txt /tmp/
RUN python -m venv /opt/ffsubsync \
    && /opt/ffsubsync/bin/pip install --no-cache-dir --require-hashes -r /tmp/requirements.txt

# ffsubsync is a Python program that runs ffmpeg, so the image can't be
# distroless like the other services': Alpine keeps it small.
FROM python:3.14-alpine3.24

RUN apk add --no-cache ffmpeg
COPY --from=ffsubsync /opt/ffsubsync /opt/ffsubsync
COPY --from=build /out/syncharr /syncharr
# Owned by the image user, so that a named volume mounted there is writable.
COPY --from=build --chown=65532:65532 /out/data /data

ENV PATH=/opt/ffsubsync/bin:$PATH \
    DATABASE_PATH=/data/syncharr.db \
    PYTHONDONTWRITEBYTECODE=1
# Not root, as distroless's nonroot user, unless run as another.
USER 65532:65532
VOLUME /data
EXPOSE 6766

# The binary checks its own health, as in the other services' images.
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s CMD ["/syncharr", "-healthcheck"]
ENTRYPOINT ["/syncharr"]
