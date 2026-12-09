# Common tasks. Everything here also works with plain go commands.

.PHONY: build test race lint golden demo clean

build:
	go build -o bin/countermark ./cmd/countermark

test:
	go test ./...

race:
	go test -race ./...

lint:
	golangci-lint run ./...

# Rewrite golden files after an intended change to a screen or report.
golden:
	go test ./internal/ui ./internal/report -update

demo: build
	./bin/countermark demo

clean:
	rm -rf bin countermark-demo-report.html countermark-report.html
