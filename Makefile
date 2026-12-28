GO_PROTOC_PLUGINS := --plugin=protoc-gen-go=bin/protoc-gen-go --plugin=protoc-gen-go-grpc=bin/protoc-gen-go-grpc

.PHONY: all engine go proto test test-engine test-go test-system sanitize clean

all: engine go

engine:
	cmake -G Ninja -B build -S . -DCMAKE_BUILD_TYPE=Release
	ninja -C build
	mkdir -p bin && install -m 755 build/trawl-index build/trawl-shard bin/

go:
	go build -o bin/ ./cmd/...

proto:
	mkdir -p gen bin
	go build -o bin/ google.golang.org/protobuf/cmd/protoc-gen-go google.golang.org/grpc/cmd/protoc-gen-go-grpc
	protoc $(GO_PROTOC_PLUGINS) -Iproto --go_out=gen --go_opt=paths=source_relative \
		--go-grpc_out=gen --go-grpc_opt=paths=source_relative proto/trawl/v1/trawl.proto

test: test-engine test-go test-system

test-engine: engine
	ctest --test-dir build --output-on-failure -j 8
	build/engine/validation/trawl-validate --batch 50 --patterns engine/validation/hand.cases
	python3 engine/validation/random_patterns.py 3000 > build/random.cases
	build/engine/validation/trawl-validate --batch 100 --patterns build/random.cases

test-go: engine
	go vet ./...
	go test -race ./...

# Starts a small cluster, then kills and restarts parts of it under load.
test-system: engine go
	go run ./bench/failover

# Runs the engine tests with each sanitizer. With libraries that are built without
# it, both report errors that are none, so the first run builds them, which takes long.
sanitize:
	engine/validation/build_sanitized_deps.sh address,undefined build-asan-deps
	cmake -G Ninja -B build-asan -S . -DTRAWL_SANITIZE=address,undefined -DCMAKE_PREFIX_PATH=$(CURDIR)/build-asan-deps
	ninja -C build-asan && ctest --test-dir build-asan --output-on-failure -j 8
	engine/validation/build_sanitized_deps.sh thread build-tsan-deps
	cmake -G Ninja -B build-tsan -S . -DTRAWL_SANITIZE=thread -DCMAKE_PREFIX_PATH=$(CURDIR)/build-tsan-deps
	ninja -C build-tsan && ctest --test-dir build-tsan --output-on-failure -j 8

clean:
	rm -rf build build-* bin
