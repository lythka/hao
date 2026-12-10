# The core of the cache rebuild: built as part of the worker, or alone (cmake -S core) for its tests, which is
# also how the sanitizer build is made: -DCACHE_SANITIZE=ON.
cmake_minimum_required(VERSION 3.20)
if(NOT DEFINED CMAKE_OSX_ARCHITECTURES)
  set(CMAKE_OSX_ARCHITECTURES "arm64;x86_64" CACHE STRING "Architectures")
endif()
project(cache-core LANGUAGES CXX)
option(CACHE_SANITIZE "Build the core and its tests with the address and undefined-behaviour sanitizers" OFF)
add_library(cache-core STATIC check.cpp json.cpp files.cpp family.cpp macho.cpp provider.cpp slide.cpp sign.cpp
  edits.cpp writer.cpp operation.cpp)
target_compile_features(cache-core PUBLIC cxx_std_17)
target_compile_options(cache-core PRIVATE -Wall -Wextra -Wconversion -Wno-sign-conversion -Werror)
target_include_directories(cache-core PUBLIC "${CMAKE_CURRENT_SOURCE_DIR}/..")
if(CACHE_SANITIZE)
  target_compile_options(cache-core PUBLIC -fsanitize=address,undefined -fno-sanitize-recover=all -fno-omit-frame-pointer -g)
  target_link_options(cache-core PUBLIC -fsanitize=address,undefined)
endif()
include(CTest)
if(BUILD_TESTING)
  find_package(Python3 COMPONENTS Interpreter REQUIRED)
  add_executable(core-tests tests/core_tests.cpp)
  target_link_libraries(core-tests PRIVATE cache-core)
  add_custom_command(TARGET core-tests POST_BUILD COMMAND codesign --force --sign - "$<TARGET_FILE:core-tests>")
  add_test(NAME core COMMAND core-tests)
  # The same binary under Rosetta: the x86_64 slice must read and write the same.
  add_test(NAME core-x86_64 COMMAND arch -x86_64 "$<TARGET_FILE:core-tests>")
  add_test(NAME core-agrees-with-python COMMAND "${Python3_EXECUTABLE}" -I -B "${CMAKE_CURRENT_SOURCE_DIR}/tests/agree.py"
    "$<TARGET_FILE:core-tests>" "${CMAKE_CURRENT_SOURCE_DIR}/../../../cache/shared-cache/src")
endif()
