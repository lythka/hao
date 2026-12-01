cmake_minimum_required(VERSION 3.22)
project(StaticSwiftTools LANGUAGES C CXX)
# Minimal host-only build of upstream Swift Static Mirror; no Swift compiler build. LLVM is a build tree's static
# libraries (LLVM_DIR, the components LLVM_COMPONENTS names), so the tools load no LLVM when they run.
set(CMAKE_CXX_STANDARD 17)
set(CMAKE_BUILD_TYPE Release)
# A universal archive needs a Darwin libtool (CMake's ar cannot combine fat objects); compilers.py gives LLVM's
if(CMAKE_LIBTOOL)
  foreach(lang C CXX)
    set(CMAKE_${lang}_CREATE_STATIC_LIBRARY "\"${CMAKE_LIBTOOL}\" -static -o <TARGET> <LINK_FLAGS> <OBJECTS>")
  endforeach()
endif()
find_package(LLVM REQUIRED CONFIG)
include_directories(${LLVM_INCLUDE_DIRS} ${SWIFT_SOURCE}/include ${SWIFT_SOURCE}/stdlib/public/SwiftShims ${CMAKE_BINARY_DIR}/include)
add_definitions(${LLVM_DEFINITIONS})
if(NOT LLVM_ENABLE_RTTI)
  add_compile_options(-fno-rtti)
endif()
llvm_map_components_to_libnames(LLVM_LIBRARIES ${LLVM_COMPONENTS})
configure_file(${SWIFT_SOURCE}/include/swift/Config.h.in ${CMAKE_BINARY_DIR}/include/swift/Config.h)
configure_file(${SWIFT_SOURCE}/include/swift/Runtime/CMakeConfig.h.in ${CMAKE_BINARY_DIR}/include/swift/Runtime/CMakeConfig.h)
add_compile_definitions(LLVM_DISABLE_ABI_BREAKING_CHECKS_ENFORCING=1 SWIFT_SUPPORT_OLD_MANGLING=1 SWIFT_STDLIB_HAS_TYPE_PRINTING=1 SWIFT_ENABLE_REFLECTION=1)
set(DEMANGLE_SOURCES Ownership.cpp Demangler.cpp Context.cpp ManglingUtils.cpp NodeDumper.cpp NodePrinter.cpp OldDemangler.cpp OldRemangler.cpp Punycode.cpp Remangler.cpp DemanglingErrorHandling.cpp)
list(TRANSFORM DEMANGLE_SOURCES PREPEND ${SWIFT_SOURCE}/lib/Demangling/)
add_library(SwiftAnalysis STATIC ${DEMANGLE_SOURCES}
 ${SWIFT_SOURCE}/stdlib/public/RemoteInspection/MetadataSource.cpp
 ${SWIFT_SOURCE}/stdlib/public/RemoteInspection/TypeLowering.cpp
 ${SWIFT_SOURCE}/stdlib/public/RemoteInspection/TypeRef.cpp
 ${SWIFT_SOURCE}/stdlib/public/RemoteInspection/TypeRefBuilder.cpp
 ${SWIFT_SOURCE}/lib/StaticMirror/BinaryScanningTool.cpp
 ${SWIFT_SOURCE}/lib/StaticMirror/ObjectFileContext.cpp)
target_link_libraries(SwiftAnalysis PUBLIC ${LLVM_LIBRARIES})
add_library(SwiftStaticMirror SHARED ${SWIFT_SOURCE}/tools/libStaticMirror/libStaticMirror.cpp)
target_link_libraries(SwiftStaticMirror PRIVATE SwiftAnalysis)
add_executable(swift-reflection-dump ${SWIFT_SOURCE}/tools/swift-reflection-dump/swift-reflection-dump.cpp)
target_link_libraries(swift-reflection-dump PRIVATE SwiftAnalysis)

add_executable(swift-static-scan scan.cpp)
target_link_libraries(swift-static-scan PRIVATE SwiftAnalysis)
add_executable(swift-type-graph-json type-graph.cpp)
target_link_libraries(swift-type-graph-json PRIVATE SwiftAnalysis)
add_executable(swift-type-resolve type-resolve.cpp)
target_link_libraries(swift-type-resolve PRIVATE SwiftAnalysis)
add_library(SwiftMemoryView SHARED memory-view.cpp)
target_link_libraries(SwiftMemoryView PRIVATE SwiftAnalysis)
