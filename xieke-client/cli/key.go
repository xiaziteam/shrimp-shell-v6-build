package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

type keyCache struct {
	Key  string `json:"key"`
	FP   string `json:"fp"`
	Mode string `json:"mode"`
}

func keyCachePath() string { return pathOf(".verified") }

func readKeyCache() *keyCache {
	b, err := os.ReadFile(keyCachePath())
	if err != nil {
		return nil
	}
	var k keyCache
	if json.Unmarshal(b, &k) != nil || k.Key == "" {
		return nil
	}
	if k.FP != fingerprint() {
		_ = os.Remove(keyCachePath())
		return nil
	}
	return &k
}

func writeKeyCache(k *keyCache) error {
	b, _ := json.Marshal(k)
	return writeFileAtomic(keyCachePath(), b, 0o600)
}

func enroll(key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return fmt.Errorf("key 为空")
	}
	cp := loadControlPlane()
	k := &keyCache{Key: key, FP: fingerprint(), Mode: "vps"}
	res, err := cp.Post("verify", map[string]any{"key_id": k.Key, "fp": k.FP, "device_name": deviceName()})
	if err != nil {
		return err
	}
	if res["ok"] != true {
		return fmt.Errorf("控制面拒绝该 key：%s", trunc(fmt.Sprint(res), 200))
	}
	if err := writeKeyCache(k); err != nil {
		return err
	}
	fmt.Printf("验证通过，本机已登记（链路 %s）\n", cp.Describe())
	return nil
}

func heartbeat() (answered bool, ok bool, msg string) {
	k := readKeyCache()
	if k == nil {
		return false, false, "无本机登记（跑 xieke enroll <key>）"
	}
	cp := loadControlPlane()
	res, err := cp.Post("heartbeat", map[string]any{"key_id": k.Key, "fp": k.FP})
	if err != nil {
		return false, false, err.Error()
	}
	if _, has := res["ok"]; !has {
		return false, false, fmt.Sprintf("返回缺 ok 字段：%s", trunc(fmt.Sprint(res), 120))
	}
	return true, res["ok"] == true, trunc(fmt.Sprint(res), 160)
}
