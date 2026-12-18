APP     := frigate-telegram-poller
VERSION ?= dev

.PHONY: build test vet fmt run docker-build up down logs

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o bin/poller ./cmd/poller

test:
	go test -race -cover ./...

vet:
	go vet ./...

fmt:
	gofmt -s -w .

run:
	go run ./cmd/poller

docker-build:
	docker build --build-arg VERSION=$(VERSION) -t $(APP):latest .

up:
	docker compose up -d --build

down:
	docker compose down

logs:
	docker compose logs -f
