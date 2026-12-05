package main

import (
	"strings"
	"testing"
)

func TestIsolatedInstanceDoesNotChangeDefaultLock(t *testing.T) {
	t.Setenv("ADMX_TEST_INSTANCE", "")
	if singleInstanceLock(NewApp()).UniqueId != "com.admx.admapp" || isolatedInstanceSuffix() != "" {
		t.Fatal("默认实例契约被改变")
	}
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv("ADMX_TEST_INSTANCE", "embedded-browser-validation")
	first := isolatedInstanceSuffix()
	if first == "" || !strings.HasPrefix(singleInstanceLock(NewApp()).UniqueId, "com.admx.admapp-test-") {
		t.Fatal("测试实例没有隔离锁")
	}
	t.Setenv("ADMX_TEST_INSTANCE", "other-validation")
	if first == isolatedInstanceSuffix() {
		t.Fatal("不同测试实例共用了标识")
	}
}
