# statefs-slack: a static binary on distroless, as a non-root user.
FROM golang:1.26.12-bookworm AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/statefs-slack ./cmd/statefs-slack

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.source="https://github.com/quantumwake/statefs-slack" \
      org.opencontainers.image.licenses="AGPL-3.0-only"
COPY --from=build /out/statefs-slack /statefs-slack
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/statefs-slack"]
CMD ["run", "--config", "/etc/statefs-slack/config.yaml"]
