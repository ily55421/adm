package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
)

// 实机回归显式设置测试标识和隔离数据目录；默认启动的锁与管道契约不变。
func isolatedInstanceSuffix() string {
	scope := os.Getenv("ADMX_TEST_INSTANCE")
	if scope == "" {
		return ""
	}
	dataDir, _ := applicationDirs()
	digest := sha256.Sum256([]byte(scope + "\x00" + filepath.Clean(dataDir)))
	return fmt.Sprintf("-test-%x", digest[:12])
}
