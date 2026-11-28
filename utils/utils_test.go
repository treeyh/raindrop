package utils

import (
	"testing"
)

func TestFileWithLineNum(t *testing.T) {
	value := FileWithLineNum()
	t.Log(value)
}

func TestGetLocalIP(t *testing.T) {
	ip, err := GetLocalIP()
	if err != nil {
		t.Fatal("get local ip fail: "+err.Error(), err)
	}
	t.Log(ip)
}

func TestGetMacAddrs(t *testing.T) {
	macs := GetMacAddrs()

	t.Log(macs)
}

func TestGetFirstMacAddr(t *testing.T) {
	mac := GetFirstMacAddr()
	macs := GetMacAddrs()
	if len(macs) > 0 && mac != macs[0] {
		t.Fatalf("expected first mac %q, got %q", macs[0], mac)
	}
	if len(macs) == 0 && mac != "" {
		t.Fatalf("expected empty mac when no interfaces have hardware addr, got %q", mac)
	}
}

func TestToJsonAndIgnoreError(t *testing.T) {
	type sample struct {
		Name string `json:"name"`
		Num  int    `json:"num"`
	}
	got, err := ToJson(sample{Name: "raindrop", Num: 42})
	if err != nil {
		t.Fatalf("ToJson failed: %v", err)
	}
	want := `{"name":"raindrop","num":42}`
	if got != want {
		t.Fatalf("ToJson = %q, want %q", got, want)
	}

	if gotIgnore := ToJsonIgnoreError(sample{Name: "raindrop", Num: 42}); gotIgnore != want {
		t.Fatalf("ToJsonIgnoreError = %q, want %q", gotIgnore, want)
	}

	// 不可序列化类型应返回错误，而 IgnoreError 返回空串
	if _, err := ToJson(make(chan int)); err == nil {
		t.Fatal("expected ToJson to fail for chan type")
	}
	if gotIgnore := ToJsonIgnoreError(make(chan int)); gotIgnore != "" {
		t.Fatalf("expected empty string on marshal error, got %q", gotIgnore)
	}
}

