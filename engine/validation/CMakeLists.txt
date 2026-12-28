# Checks the engine against a plain RE2 scan on large sets of patterns.
add_library(trawl_validation STATIC check.cc corpus.cc left_out.cc limited.cc long_lines.cc made_text.cc
                                    plan_check.cc reduce.cc)
target_include_directories(trawl_validation PUBLIC .)
target_link_libraries(trawl_validation PUBLIC trawl_core Threads::Threads PRIVATE trawl_warnings)

add_executable(trawl-validate cases.cc report.cc trawl_validate.cc)
target_link_libraries(trawl-validate PRIVATE trawl_validation protobuf::libprotobuf Threads::Threads trawl_warnings)
