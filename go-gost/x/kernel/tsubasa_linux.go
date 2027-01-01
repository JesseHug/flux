//go:build linux

package kernel

import (
	"errors"
	"fmt"
	"os"
)

func checkTsubasaHost() error {
	if _, err := os.Stat("/dev/net/tun"); err != nil {
		if os.IsNotExist(err) {
			return errors.New("服务器缺少 /dev/net/tun 设备，无法运行 Tsubasa 内核（请在宿主机或面板中开启 TUN/TAP）")
		}
		return fmt.Errorf("检查 /dev/net/tun 失败: %v", err)
	}
	return nil
}
