# libFuzzer targets. Apple's Clang does not ship libFuzzer; Homebrew's does:
#
#   cmake -G Ninja -B build-fuzz -S . -DTRAWL_FUZZ=ON -DTRAWL_SANITIZE=address,undefined \
#     -DCMAKE_CXX_COMPILER="$(brew --prefix llvm)/bin/clang++"
#
# See run.sh for running them.
foreach(library trawl_core trawl_validation)
  target_compile_options(${library} PRIVATE -fsanitize=fuzzer-no-link)
endforeach()

add_library(trawl_segment_image STATIC segment_image.cc)
target_compile_options(trawl_segment_image PRIVATE -fsanitize=fuzzer-no-link)
target_link_libraries(trawl_segment_image PUBLIC trawl_core PRIVATE trawl_warnings)

foreach(name search segment postings finder planner)
  add_executable(${name}_fuzzer ${name}_fuzzer.cc)
  target_compile_options(${name}_fuzzer PRIVATE -fsanitize=fuzzer)
  target_link_options(${name}_fuzzer PRIVATE -fsanitize=fuzzer)
  target_link_libraries(${name}_fuzzer PRIVATE trawl_segment_image trawl_validation trawl_warnings)
endforeach()
