FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod ./
COPY main.go ./
RUN CGO_ENABLED=0 go build -o /mock-cp .

FROM alpine:3
COPY --from=build /mock-cp /mock-cp
# Unprivileged (nobody); listens on :8080 (> 1024).
USER 65534:65534
ENTRYPOINT ["/mock-cp"]
