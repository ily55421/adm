#!/bin/bash
set -euo pipefail

APP_NAME="ADMX"
APP_PATH="/Applications/$APP_NAME.app"

echo "=== macOS 应用隔离属性修复工具 ==="
if [ ! -d "$APP_PATH" ]; then
    echo "错误: 找不到应用程序 $APP_PATH"
    echo "请先将 $APP_NAME.app 拖到 Applications 文件夹"
    exit 1
fi

xattr -cr "$APP_PATH"
codesign --force --deep --sign - "$APP_PATH"
codesign -vvv "$APP_PATH"
echo "=== 修复完成: $APP_PATH ==="
