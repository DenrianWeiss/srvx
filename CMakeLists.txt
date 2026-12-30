cmake_minimum_required(VERSION 3.16)
project(srvx VERSION 0.1.0 LANGUAGES C)

include(GNUInstallDirs)
if(WIN32)
    set(srvx_deps advapi32 shell32 ole32 uuid bcrypt)
else()
    find_package(Threads REQUIRED)
    set(srvx_deps Threads::Threads)
endif()
option(SRVX_BUILD_CTL "Build srvxctl" ON)

add_library(srvxc_objects OBJECT client/srvxc.c)
target_compile_features(srvxc_objects PRIVATE c_std_11)
target_include_directories(srvxc_objects PRIVATE include)
target_link_libraries(srvxc_objects PRIVATE ${srvx_deps})
set_target_properties(srvxc_objects PROPERTIES POSITION_INDEPENDENT_CODE ON C_VISIBILITY_PRESET hidden)

add_library(srvxc_static STATIC $<TARGET_OBJECTS:srvxc_objects>)
if(WIN32)
    add_library(srvxc_shared SHARED client/srvxc.c)
    target_compile_features(srvxc_shared PRIVATE c_std_11)
    target_compile_definitions(srvxc_shared PRIVATE SRVX_BUILD_DLL INTERFACE SRVX_USE_DLL)
    if(MINGW)
        target_link_options(srvxc_shared PRIVATE -static)
    endif()
else()
    add_library(srvxc_shared SHARED $<TARGET_OBJECTS:srvxc_objects>)
endif()
foreach(target srvxc_static srvxc_shared)
    set_target_properties(${target} PROPERTIES OUTPUT_NAME srvxc)
    target_include_directories(${target} PUBLIC "$<BUILD_INTERFACE:${CMAKE_CURRENT_SOURCE_DIR}/include>" "$<INSTALL_INTERFACE:${CMAKE_INSTALL_INCLUDEDIR}>")
    target_link_libraries(${target} PUBLIC ${srvx_deps})
endforeach()
if(WIN32)
    set_target_properties(srvxc_shared PROPERTIES PREFIX "")
    set_target_properties(srvxc_static PROPERTIES OUTPUT_NAME srvxc_static)
endif()
set_target_properties(srvxc_shared PROPERTIES VERSION ${PROJECT_VERSION} SOVERSION 1)

set(amalgamation "${CMAKE_CURRENT_BINARY_DIR}/srvxc-single.c")
add_custom_command(OUTPUT "${amalgamation}"
    COMMAND "${CMAKE_COMMAND}"
        "-DSRVX_HEADER=${CMAKE_CURRENT_SOURCE_DIR}/include/srvx.h"
        "-DSRVX_SOURCE=${CMAKE_CURRENT_SOURCE_DIR}/client/srvxc.c"
        "-DSRVX_OUTPUT=${amalgamation}"
        -P "${CMAKE_CURRENT_SOURCE_DIR}/client/amalgamate.cmake"
    DEPENDS include/srvx.h client/srvxc.c client/windows.inc client/amalgamate.cmake
    VERBATIM)
add_custom_target(srvxc_single ALL DEPENDS "${amalgamation}")

if(SRVX_BUILD_CTL)
    add_executable(srvxctl client/srvxctl.c)
    target_compile_features(srvxctl PRIVATE c_std_11)
    target_link_libraries(srvxctl PRIVATE srvxc_static)
    if(MINGW)
        target_link_options(srvxctl PRIVATE -municode -static)
    endif()
    install(TARGETS srvxctl RUNTIME DESTINATION "${CMAKE_INSTALL_BINDIR}")
endif()
install(TARGETS srvxc_static srvxc_shared
    RUNTIME DESTINATION "${CMAKE_INSTALL_BINDIR}"
    ARCHIVE DESTINATION "${CMAKE_INSTALL_LIBDIR}"
    LIBRARY DESTINATION "${CMAKE_INSTALL_LIBDIR}")
install(FILES include/srvx.h DESTINATION "${CMAKE_INSTALL_INCLUDEDIR}")
install(FILES "${amalgamation}" DESTINATION "${CMAKE_INSTALL_DATADIR}/srvx")
