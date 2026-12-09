cmake_minimum_required(VERSION 3.20)
set(CMAKE_OSX_ARCHITECTURES "arm64;x86_64" CACHE STRING "Worker architectures")
project(cache-rebuild LANGUAGES C CXX)
find_package(LLVM 15.0.7 EXACT REQUIRED CONFIG)
set(HAO_WORKER_DIR "${CMAKE_CURRENT_SOURCE_DIR}/../../worker/lib" CACHE PATH "Worker protocol C library")
set(DYLD_SOURCE "${CMAKE_CURRENT_SOURCE_DIR}/../../../third_party/dyld" CACHE PATH "Pinned dyld-1378 checkout")
if(NOT EXISTS "${DYLD_SOURCE}/include/mach-o/dyld_cache_format.h")
  message(FATAL_ERROR "Set DYLD_SOURCE to the pinned dyld checkout")
endif()
configure_file("${DYLD_SOURCE}/include/mach-o/dyld_cache_format.h" "${CMAKE_CURRENT_BINARY_DIR}/dyld-format/dyld_cache_format.h" COPYONLY)
include(CTest)
add_subdirectory(core)
# Each phase is one operation in its folder; a new file there is picked up without a change here.
file(GLOB PHASES CONFIGURE_DEPENDS prepare/*.cpp emit/*.cpp programs/*.cpp sidecars/*.cpp metadata/*.cpp tables/*.cpp loaders/*.cpp assemble/*.cpp patch/*.cpp rebuild/*.cpp)
add_executable(cache-rebuild main.cpp files.cpp inputs.cpp audit.cpp package_objc.cpp table_check.cpp worker.cpp ${PHASES} "${HAO_WORKER_DIR}/hao_worker.c")
target_link_libraries(cache-rebuild PRIVATE cache-core)
target_compile_features(cache-rebuild PRIVATE cxx_std_17)
target_include_directories(cache-rebuild PRIVATE "${HAO_WORKER_DIR}" "${CMAKE_CURRENT_BINARY_DIR}/dyld-format" ${LLVM_INCLUDE_DIRS})
target_compile_definitions(cache-rebuild PRIVATE ${LLVM_DEFINITIONS})
target_compile_options(cache-rebuild PRIVATE "$<$<COMPILE_LANGUAGE:CXX>:-fno-rtti>")
llvm_map_components_to_libnames(libs support)
target_link_libraries(cache-rebuild PRIVATE ${libs} "-lAppleArchive" "-lz" "-framework CoreFoundation")
add_custom_command(TARGET cache-rebuild POST_BUILD
  COMMAND codesign --force --sign - --timestamp=none --identifier org.hao.cache-rebuild "$<TARGET_FILE:cache-rebuild>"
  COMMAND ${CMAKE_COMMAND} -E copy_if_different "${LLVM_BUILD_MAIN_SRC_DIR}/LICENSE.TXT" "$<TARGET_FILE_DIR:cache-rebuild>/LLVM-LICENSE.TXT"
  COMMAND ${CMAKE_COMMAND} -E copy_if_different "${DYLD_SOURCE}/APPLE_LICENSE" "$<TARGET_FILE_DIR:cache-rebuild>/dyld-APPLE_LICENSE"
  COMMAND ${CMAKE_COMMAND} -E copy_if_different "${CMAKE_CURRENT_SOURCE_DIR}/../../cache/shared-cache/licenses/dyld-APSL-NOTICE.txt" "$<TARGET_FILE_DIR:cache-rebuild>/dyld-APSL-NOTICE.txt")
if(BUILD_TESTING)
  find_package(Python3 COMPONENTS Interpreter REQUIRED)
  add_test(NAME cache-intake COMMAND "${Python3_EXECUTABLE}" -B "${CMAKE_CURRENT_SOURCE_DIR}/ctest_intake.py" "$<TARGET_FILE:cache-rebuild>")
  add_test(NAME cache-prepare COMMAND "${Python3_EXECUTABLE}" -I -B "${CMAKE_CURRENT_SOURCE_DIR}/prepare/ctest_prepare.py"
    "$<TARGET_FILE:cache-rebuild>" "$<TARGET_FILE:core-tests>" "${CMAKE_CURRENT_SOURCE_DIR}/../../cache/shared-cache/src")
  add_test(NAME cache-emit COMMAND "${Python3_EXECUTABLE}" -I -B "${CMAKE_CURRENT_SOURCE_DIR}/emit/ctest_emit.py" "$<TARGET_FILE:cache-rebuild>")
endif()
