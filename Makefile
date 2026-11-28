BINARY := serverctl
PARAMS ?= --package --output $(CURDIR)/dist

.PHONY: all build fmt vet test clean install package

all: build

build:
	go build -trimpath -o $(BINARY) .

fmt:
	gofmt -w main.go complete.go

vet:
	go vet ./...

test: build
	@sh test.sh

# native package for this distro (deb, rpm, pacman or tarball) in ./dist
package:
	./install.sh $(PARAMS)

clean:
	rm -f $(BINARY)
	rm -rf dist

install: build
	install -Dm755 $(BINARY) $(HOME)/.local/bin/$(BINARY)
