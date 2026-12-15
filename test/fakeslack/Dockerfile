# The fake Slack of the kind end to end test (test/e2e/run.sh). Build it
# from the repository root: docker build -f test/fakeslack/Dockerfile .
FROM golang:1.26.12-bookworm AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/fakeslack ./test/fakeslack/cmd/fakeslack

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/fakeslack /fakeslack
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/fakeslack"]
