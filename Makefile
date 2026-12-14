ARCH ?= $(shell go env GOARCH)
GOARM ?= 7

.PHONY: build test test-lan
build:
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) GOARM=$(GOARM) go build -trimpath -ldflags='-s -w' -o dist/inklink-linux-$(ARCH) .

test:
	go vet ./...
	go test -race ./...

test-lan:
	go test -tags integration -c -o dist/lan.test .
	unshare -Urn sh -ec '\
		ip link set lo up; \
		ip link add lan type veth peer name phone; \
		ip addr add 192.168.10.1/24 dev lan; \
		ip addr add 192.168.10.2/24 dev phone; \
		ip link set lan up; ip link set phone up; \
		sysctl -qw net.ipv4.conf.all.accept_local=1; \
		dist/lan.test -test.v -test.run=TestVirtualLAN'
