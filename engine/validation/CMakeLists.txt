# Checks the engine against a plain RE2 scan on large sets of patterns.
add_executable(trawl-validate cases.cc check.cc corpus.cc reduce.cc report.cc trawl_validate.cc)
target_link_libraries(trawl-validate PRIVATE trawl_core protobuf::libprotobuf Threads::Threads trawl_warnings)
