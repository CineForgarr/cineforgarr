.PHONY: check build
check:
	@unformatted="$$(gofmt -l cmd internal)"; test -z "$$unformatted" || { printf '%s\n' "$$unformatted"; exit 1; }
	go mod verify
	GOMAXPROCS=2 go vet -p 2 ./...
	GOMAXPROCS=2 go test -p 2 -count=1 ./...

build:
	CGO_ENABLED=0 GOMAXPROCS=2 go build -p 2 -trimpath ./cmd/cineforgarr
