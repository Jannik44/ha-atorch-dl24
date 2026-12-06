# Wird vom Supervisor auf dem HA-Gerät gebaut. Go kompiliert auf der Build-Plattform
# direkt für die Zielarchitektur (schnell, keine Emulation nötig).
FROM --platform=$BUILDPLATFORM golang:1.23-alpine AS build
ARG TARGETARCH
WORKDIR /src
COPY app/go.mod app/go.sum ./
RUN go mod download
COPY app/ ./
RUN CGO_ENABLED=0 GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /atorch-dl24 .

# Multi-Arch-Basisimage von Home Assistant (amd64, aarch64)
FROM ghcr.io/home-assistant/base:3.24
COPY --from=build /atorch-dl24 /usr/bin/atorch-dl24
# BlueZ des Hosts über host_dbus
ENV DBUS_SYSTEM_BUS_ADDRESS=unix:path=/run/dbus/system_bus_socket
# s6-overlay umgehen: /init leert sonst die Umgebung (SUPERVISOR_TOKEN fehlt)
ENTRYPOINT ["/usr/bin/atorch-dl24"]
CMD []
