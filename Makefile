VERSION ?= 0.1.0
LDFLAGS := -s -w -X main.version=$(VERSION)
TARGETS := linux/amd64 linux/arm64 linux/arm darwin/arm64 darwin/amd64

all: test
	@mkdir -p dist
	@for t in $(TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch GOARM=6 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/xraid-$$os-$$arch . || exit 1; \
		echo dist/xraid-$$os-$$arch; \
	done

test:
	go vet ./...
	go test ./...

clean:
	rm -rf dist

.PHONY: all test clean
