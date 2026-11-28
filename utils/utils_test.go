package utils

import (
	"net"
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

func TestSelectLocalIP(t *testing.T) {
	mustIPNet := func(cidr string) net.Addr {
		ip, ipNet, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatalf("ParseCIDR(%q) failed: %v", cidr, err)
		}
		ipNet.IP = ip
		return ipNet
	}

	// 1. 双栈场景：即便 IPv6 排在前面，也优先返回 IPv4
	addrsDual := []net.Addr{
		&net.TCPAddr{IP: net.ParseIP("1.2.3.4"), Port: 80}, // 非 *net.IPNet，应跳过
		mustIPNet("127.0.0.1/8"),                           // loopback，应跳过
		mustIPNet("fe80::1/64"),                            // link-local，应跳过
		mustIPNet("2001:db8::1/64"),                        // 全局单播 IPv6
		mustIPNet("10.0.0.12/24"),                          // 全局单播 IPv4（优先）
	}
	if ip, err := selectLocalIP(addrsDual); err != nil || ip != "10.0.0.12" {
		t.Fatalf("selectLocalIP(dual) = (%q, %v), want (10.0.0.12, nil)", ip, err)
	}

	// 2. 纯 IPv6 场景：回退返回全局单播 IPv6
	addrsV6Only := []net.Addr{
		mustIPNet("::1/128"),
		mustIPNet("fe80::1/64"),
		mustIPNet("2001:db8::2/64"),
	}
	if ip, err := selectLocalIP(addrsV6Only); err != nil || ip != "2001:db8::2" {
		t.Fatalf("selectLocalIP(v6only) = (%q, %v), want (2001:db8::2, nil)", ip, err)
	}

	// 3. 无可用非回环全局单播地址时必须返回明确错误，不得静默返回 ("", nil)
	for _, emptySet := range [][]net.Addr{
		nil,
		{mustIPNet("127.0.0.1/8"), mustIPNet("::1/128"), mustIPNet("169.254.1.1/16")},
	} {
		if ip, err := selectLocalIP(emptySet); err == nil || ip != "" {
			t.Fatalf("selectLocalIP(empty/loopback) = (%q, %v), want (\"\", error)", ip, err)
		}
	}
}


