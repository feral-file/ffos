# Embed the reviewed bundle. The host never evaluates a file from the device.
set(guard_dir "${CMAKE_CURRENT_LIST_DIR}/../assets/fragment-guard")
set_property(DIRECTORY APPEND PROPERTY CMAKE_CONFIGURE_DEPENDS
  "${guard_dir}/geometry.mjs" "${guard_dir}/guard.mjs" "${guard_dir}/simplex3.glsl")
file(READ "${guard_dir}/guard.mjs" guard_script)
file(READ "${guard_dir}/simplex3.glsl" simplex_source)
file(READ "${guard_dir}/geometry.mjs" geometry_script)
string(REPLACE "import { geometry } from './geometry.mjs';" "" guard_script "${guard_script}")
string(PREPEND guard_script "${geometry_script}\n")
string(REPLACE "export function " "function " guard_script "${guard_script}")
configure_file("${CMAKE_CURRENT_LIST_DIR}/fragment_guard.hpp.in"
  "${CMAKE_CURRENT_BINARY_DIR}/fragment_guard.hpp" @ONLY)
