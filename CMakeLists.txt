cmake_minimum_required(VERSION 3.25)
project(trawl LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 20)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_CXX_EXTENSIONS OFF)
set(CMAKE_EXPORT_COMPILE_COMMANDS ON)
if(NOT CMAKE_BUILD_TYPE)
  set(CMAKE_BUILD_TYPE RelWithDebInfo)
endif()

# address,undefined or thread
set(TRAWL_SANITIZE "" CACHE STRING "Sanitizers to build with")
option(TRAWL_FUZZ "Build libFuzzer targets (needs a Clang that ships libFuzzer)" OFF)
if(TRAWL_SANITIZE)
  add_compile_options(-fsanitize=${TRAWL_SANITIZE} -fno-omit-frame-pointer -fno-sanitize-recover=all)
  add_link_options(-fsanitize=${TRAWL_SANITIZE})
endif()

find_package(Threads REQUIRED)
find_package(absl CONFIG REQUIRED)
find_package(re2 CONFIG REQUIRED)

add_library(trawl_warnings INTERFACE)
target_compile_options(trawl_warnings INTERFACE -Wall -Wextra -Wshadow -Wconversion -Wno-sign-conversion)

file(GLOB TRAWL_CORE_SOURCES CONFIGURE_DEPENDS engine/src/core/*.cc)
add_library(trawl_core STATIC ${TRAWL_CORE_SOURCES})
target_include_directories(trawl_core PUBLIC engine/src)
target_link_libraries(trawl_core
  PUBLIC re2::re2 absl::crc32c absl::flat_hash_map absl::status absl::statusor absl::strings
  PRIVATE absl::cleanup Threads::Threads trawl_warnings)
if(CMAKE_SYSTEM_PROCESSOR MATCHES "x86_64|AMD64")
  target_compile_options(trawl_core PRIVATE -mavx2)
endif()

find_package(Protobuf CONFIG REQUIRED)
find_package(gRPC CONFIG REQUIRED)

add_library(trawl_proto STATIC proto/trawl/v1/trawl.proto)
target_link_libraries(trawl_proto PUBLIC gRPC::grpc++ protobuf::libprotobuf)
target_include_directories(trawl_proto SYSTEM PUBLIC ${CMAKE_CURRENT_BINARY_DIR}/gen)
file(MAKE_DIRECTORY ${CMAKE_CURRENT_BINARY_DIR}/gen)
protobuf_generate(TARGET trawl_proto LANGUAGE cpp
  IMPORT_DIRS proto PROTOC_OUT_DIR ${CMAKE_CURRENT_BINARY_DIR}/gen)
protobuf_generate(TARGET trawl_proto LANGUAGE grpc
  GENERATE_EXTENSIONS .grpc.pb.h .grpc.pb.cc
  PLUGIN "protoc-gen-grpc=$<TARGET_FILE:gRPC::grpc_cpp_plugin>"
  IMPORT_DIRS proto PROTOC_OUT_DIR ${CMAKE_CURRENT_BINARY_DIR}/gen)

file(GLOB TRAWL_SERVER_SOURCES CONFIGURE_DEPENDS engine/src/server/*.cc)
add_library(trawl_server STATIC ${TRAWL_SERVER_SOURCES})
target_link_libraries(trawl_server
  PUBLIC trawl_core trawl_proto absl::any_invocable
  PRIVATE absl::log absl::random_random Threads::Threads trawl_warnings)

add_executable(trawl-index engine/tools/trawl_index.cc)
target_link_libraries(trawl-index PRIVATE trawl_core trawl_proto trawl_warnings)

add_executable(trawl-shard engine/tools/trawl_shard.cc)
target_link_libraries(trawl-shard PRIVATE
  trawl_server gRPC::grpc++_reflection absl::log absl::log_initialize absl::log_globals trawl_warnings)

enable_testing()
find_package(GTest CONFIG REQUIRED)
include(GoogleTest)
file(GLOB TRAWL_CORE_TESTS CONFIGURE_DEPENDS engine/tests/core/*.cc)
add_executable(core_tests ${TRAWL_CORE_TESTS})
target_link_libraries(core_tests PRIVATE trawl_core GTest::gtest_main trawl_warnings)
gtest_discover_tests(core_tests DISCOVERY_TIMEOUT 60)

file(GLOB TRAWL_SERVER_TESTS CONFIGURE_DEPENDS engine/tests/server/*.cc)
add_executable(server_tests ${TRAWL_SERVER_TESTS})
target_include_directories(server_tests PRIVATE engine/tests/core)
target_link_libraries(server_tests PRIVATE trawl_server GTest::gtest_main trawl_warnings)
gtest_discover_tests(server_tests DISCOVERY_TIMEOUT 60)

find_package(benchmark CONFIG QUIET)
if(benchmark_FOUND)
  add_executable(search_bench engine/bench/search_bench.cc)
  target_link_libraries(search_bench PRIVATE trawl_core benchmark::benchmark trawl_warnings)
endif()

# Validation against a full scan, and fuzzing: engine/validation, engine/fuzz.
add_subdirectory(engine/validation)
if(TRAWL_FUZZ)
  add_subdirectory(engine/fuzz)
endif()
