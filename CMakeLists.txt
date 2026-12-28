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

enable_testing()
find_package(GTest CONFIG REQUIRED)
include(GoogleTest)
file(GLOB TRAWL_CORE_TESTS CONFIGURE_DEPENDS engine/tests/core/*.cc)
add_executable(core_tests ${TRAWL_CORE_TESTS})
target_link_libraries(core_tests PRIVATE trawl_core GTest::gtest_main trawl_warnings)
gtest_discover_tests(core_tests DISCOVERY_TIMEOUT 60)
