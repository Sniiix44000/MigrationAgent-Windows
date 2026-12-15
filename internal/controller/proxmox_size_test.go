package controller

import (
	"encoding/json"
	"testing"
)

func TestProxmoxConfiguredSize(t *testing.T) {
	for _, tc := range []struct {
		setting string
		size    uint64
		valid   bool
	}{
		{"lvm:vm-127-disk-0,size=80G,format=raw", 80 << 30, true},
		{"lvm:vm-127-disk-0,size=512M", 512 << 20, true},
		{"lvm:vm-127-disk-0,size=512", 512, true},
		{"lvm:vm-127-disk-0", 0, false},
		{"lvm:vm-127-disk-0,size=0G", 0, false},
		{"lvm:vm-127-disk-0,size=18446744073709551615G", 0, false},
		{"lvm:vm-127-disk-0,size=80G,size=2G", 0, false},
		{"lvm:vm-127-disk-0,size=-1G", 0, false},
	} {
		raw, _ := json.Marshal(tc.setting)
		size, ok := proxmoxConfiguredSize(raw)
		if size != tc.size || ok != tc.valid {
			t.Errorf("%q: got %d, %t", tc.setting, size, ok)
		}
	}
}
