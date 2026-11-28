package utils

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

var raindropSourceDir string

func init() {
	_, file, _, _ := runtime.Caller(0)
	raindropSourceDir = regexp.MustCompile(`utils.utils\.go`).ReplaceAllString(file, "")
}

func FileWithLineNum() string {
	for i := 2; i < 15; i++ {
		_, file, line, ok := runtime.Caller(i)
		//  && strings.HasPrefix(file, raindropSourceDir)
		if ok && !strings.HasSuffix(file, "_test.go") {
			return file + ":" + strconv.FormatInt(int64(line), 10)
		}
	}
	return ""
}

func ToJson(obj interface{}) (string, error) {
	bs, err := json.Marshal(obj)
	return string(bs), err
}

func ToJsonIgnoreError(obj interface{}) string {
	bs, _ := json.Marshal(obj)
	return string(bs)
}

// GetLocalIP 获取本机非回环 IP（优先返回 IPv4，纯 IPv6 环境回退 IPv6，无可用地址时返回明确错误）
func GetLocalIP() (string, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return "", err
	}
	return selectLocalIP(addrs)
}

func selectLocalIP(addrs []net.Addr) (string, error) {
	var fallbackIPv6 string
	for _, addr := range addrs {
		ipAddr, ok := addr.(*net.IPNet)
		if !ok {
			continue
		}
		if ipAddr.IP.IsLoopback() || !ipAddr.IP.IsGlobalUnicast() {
			continue
		}
		if ip4 := ipAddr.IP.To4(); ip4 != nil {
			return ip4.String(), nil
		}
		if fallbackIPv6 == "" {
			fallbackIPv6 = ipAddr.IP.String()
		}
	}
	if fallbackIPv6 != "" {
		return fallbackIPv6, nil
	}
	return "", errors.New("no non-loopback local IP address found")
}

func GetMacAddrs() (macAddrs []string) {
	netInterfaces, err := net.Interfaces()
	if err != nil {
		fmt.Printf("fail to get net interfaces: %v", err)
		return macAddrs
	}

	for _, netInterface := range netInterfaces {
		macAddr := netInterface.HardwareAddr.String()
		if len(macAddr) == 0 {
			continue
		}

		macAddrs = append(macAddrs, macAddr)
	}
	return macAddrs
}

func GetFirstMacAddr() string {
	macs := GetMacAddrs()
	if len(macs) > 0 {
		return macs[0]
	}
	return ""
}
