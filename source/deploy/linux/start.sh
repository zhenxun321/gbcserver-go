#!/bin/sh
# 一体启动 Web/API 与统一插件 listener（默认 18094）；插件 JAR 仍由 Spigot/Paper/Purpur/Leaves/Folia 加载。
set -eu
package_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
executable="$package_dir/gbcserver"
if [ ! -x "$executable" ]; then
    executable="$package_dir/bin/gbcserver"
fi
data_dir="$package_dir/gbcserver"
exec "$executable" start --background --data-dir "$data_dir" "$@"
