//go:build !linux

package sysnet

type ethtoolInfo struct {
	driver, version, firmware, permAddr, port, autoneg string
}

func queryEthtool(string) ethtoolInfo { return ethtoolInfo{} }
