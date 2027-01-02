cmake_minimum_required(VERSION 3.16)
project(plume_capture LANGUAGES CXX)

if(NOT CMAKE_CONFIGURATION_TYPES AND NOT CMAKE_BUILD_TYPE)
    set(CMAKE_BUILD_TYPE Release CACHE STRING "Build type" FORCE)
endif()

set(CMAKE_CXX_STANDARD 17)
set(CMAKE_CXX_STANDARD_REQUIRED ON)

add_library(plume-capture SHARED
    capture_api.cpp
    audio_wasapi.cpp
    dxgi_capture.cpp
    mf_encoder.cpp
)

target_compile_definitions(plume-capture PRIVATE PLUME_BUILD_DLL)

set(OPUS_ROOT "${CMAKE_CURRENT_SOURCE_DIR}/../../build/opus")
if(EXISTS "${OPUS_ROOT}/lib/libopus.a")
    target_compile_definitions(plume-capture PRIVATE PLUME_HAS_OPUS)
    target_include_directories(plume-capture PRIVATE "${OPUS_ROOT}/include")
    target_link_libraries(plume-capture PRIVATE "${OPUS_ROOT}/lib/libopus.a")
endif()

target_link_libraries(plume-capture PRIVATE
    d3d11
    dxgi
    mfplat
    mfuuid
    mf
    ole32
    oleaut32
    uuid
    gdi32
    user32
)

if(MSVC)
    target_compile_options(plume-capture PRIVATE /utf-8)
endif()

if(MINGW)
    target_link_options(plume-capture PRIVATE -static -static-libgcc -static-libstdc++ -Wl,--nxcompat -Wl,--dynamicbase -Wl,--high-entropy-va)
endif()
