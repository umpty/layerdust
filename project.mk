PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64
LAYERDUST_DAEMON ?= $(if $(shell docker version 2> /dev/null),tcp://127.0.0.1:23750)
export LAYERDUST_DAEMON

test: daemon

.PHONY: daemon
daemon:
	scripts/daemon
