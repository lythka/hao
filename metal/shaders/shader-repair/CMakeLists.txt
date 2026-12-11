cmake_minimum_required(VERSION 3.20)
set(CMAKE_OSX_ARCHITECTURES "arm64;x86_64" CACHE STRING "worker architectures")
set(CMAKE_OSX_DEPLOYMENT_TARGET "13.0" CACHE STRING "oldest supported macOS")
project(shader-repair LANGUAGES C CXX)
find_package(LLVM 15.0.7 EXACT REQUIRED CONFIG)
set(HAO_WORKER_DIR "${CMAKE_CURRENT_SOURCE_DIR}/../../../cryptex/rebuild/worker/lib" CACHE PATH "worker protocol library")
add_executable(shader-repair main.cpp container.cpp repair.cpp
    half-vector.cpp matrix.cpp metadata.cpp names.cpp nulls.cpp offsets.cpp optimize.cpp storage.cpp textures.cpp "${HAO_WORKER_DIR}/hao_worker.c")
target_compile_features(shader-repair PRIVATE cxx_std_17)
target_include_directories(shader-repair PRIVATE "${HAO_WORKER_DIR}" ${LLVM_INCLUDE_DIRS})
target_compile_definitions(shader-repair PRIVATE ${LLVM_DEFINITIONS})
target_compile_options(shader-repair PRIVATE "$<$<COMPILE_LANGUAGE:CXX>:-fno-rtti>")
llvm_map_components_to_libnames(air_libs asmparser bitreader bitwriter passes core support)
target_link_libraries(shader-repair PRIVATE ${air_libs})
# Only the LLVM code the worker reaches, and no local symbols: a release carries it.
target_link_options(shader-repair PRIVATE -Wl,-dead_strip -Wl,-x)
add_custom_command(TARGET shader-repair POST_BUILD
    COMMAND codesign --force --sign - --timestamp=none --identifier org.hao.shader-repair "$<TARGET_FILE:shader-repair>"
    COMMAND ${CMAKE_COMMAND} -E copy_if_different "${LLVM_BUILD_MAIN_SRC_DIR}/LICENSE.TXT" "$<TARGET_FILE_DIR:shader-repair>/LICENSE.TXT")
include(CTest)
if(BUILD_TESTING)
    find_package(Python3 COMPONENTS Interpreter REQUIRED)
    add_test(NAME shader-repair COMMAND "${Python3_EXECUTABLE}" -B
        "${CMAKE_CURRENT_SOURCE_DIR}/ctest_worker.py" "$<TARGET_FILE:shader-repair>" "${LLVM_TOOLS_BINARY_DIR}/llvm-as")
endif()
