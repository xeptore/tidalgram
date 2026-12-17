# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.5 AS build
ARG TARGETARCH
RUN <<eot
  set -Eeux
  apt-get update
  apt-get upgrade -y
  apt-get install -y curl jq tar xz-utils git
  sh -c "$(curl --location https://taskfile.dev/install.sh)" -- -d -b /usr/local/bin/
eot
RUN useradd -m -u 1001 dev
USER dev
WORKDIR /home/dev/src
COPY --chown=dev:dev go.mod go.sum Taskfile.yaml ./
COPY --chown=dev:dev cmd/ ./cmd/
COPY --chown=dev:dev internal/ ./internal/
RUN CGO_ENABLED=0 GOARCH=${TARGETARCH} task build

FROM lscr.io/linuxserver/ffmpeg:version-9.0-cli
RUN <<eot
  set -Eeux
  useradd -m -u 1000 nonroot
  apt-get update -y
  apt-get upgrade -y
  apt-get install -y libjpeg-turbo-progs
  apt-get clean
  rm -rf /var/lib/apt/lists/*
eot
USER nonroot
COPY --chown=nonroot:nonroot --from=build /home/dev/src/bin/tidalgram /home/nonroot/tidalgram
COPY --from=build /home/dev/src/internal/titlecard/fonts/*-OFL.txt /usr/share/licenses/tidalgram/
WORKDIR /home/nonroot
ENV TZ=UTC
STOPSIGNAL SIGINT
ENTRYPOINT [ "/home/nonroot/tidalgram" ]
