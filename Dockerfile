FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY web ./web
ARG TARGETOS=linux
ARG TARGETARCH
ARG TARGETVARIANT
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -trimpath -ldflags='-s -w' -o /inklink .

FROM scratch
COPY --from=build /inklink /inklink
COPY THIRD_PARTY_NOTICES /THIRD_PARTY_NOTICES
USER 65532:65532
EXPOSE 8631/tcp 5353/udp
ENTRYPOINT ["/inklink"]
