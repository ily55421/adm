#!/bin/bash
set -euo pipefail

APP_NAME="ADMX"
APP_PATH="desktop-go/build/bin/$APP_NAME.app"

echo "=== macOS 自签名脚本 ==="
if [ ! -d "$APP_PATH" ]; then
    echo "错误: 找不到应用程序 $APP_PATH"
    echo "请先在 macOS 上运行: pnpm desktop:build:macos"
    exit 1
fi

echo "1. 清理隔离属性..."
xattr -cr "$APP_PATH"
echo "2. 对应用 bundle 进行 ad-hoc 签名..."
codesign --force --deep --sign - --options runtime "$APP_PATH"
echo "3. 验证签名..."
codesign -vvv "$APP_PATH"
echo "4. 再次清理隔离属性..."
xattr -cr "$APP_PATH"
echo "=== 签名完成: $APP_PATH ==="
