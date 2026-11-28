BINARY := servermd

.PHONY: all build fmt vet test clean install

all: build

build:
	go build -trimpath -o $(BINARY) .

fmt:
	gofmt -w main.go complete.go

vet:
	go vet ./...

test: build
	@sh test.sh

clean:
	rm -f $(BINARY)

install: build
	install -Dm755 $(BINARY) $(HOME)/.local/bin/$(BINARY)
