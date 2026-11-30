.PHONY: all build test test-race bench correctness trace serve clean

BIN := windowbench

build:
	go build -o $(BIN) ./cmd/windowbench

test:
	go test ./...

test-race:
	go test -race ./...

correctness: build
	./$(BIN) correctness -out webdata

bench: build
	./$(BIN) bench -out webdata

trace: build
	./$(BIN) trace -out webdata

all: build
	./$(BIN) all -out webdata

serve: build
	./$(BIN) serve -addr :8080 -dir webdata

clean:
	rm -rf webdata $(BIN)
