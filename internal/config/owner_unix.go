//go:build !windows

package config

import (
	"os"
	"os/user"
	"strconv"
	"strings"
	"syscall"
)

// DetectDirOwnerUser mengembalikan username non-root pemilik direktori (UID 1000..60000), atau "" bila root/tidak dikenal.
func DetectDirOwnerUser(dirPath string) string {
	clean := strings.TrimSpace(dirPath)
	if clean == "" {
		return ""
	}
	fi, err := os.Stat(clean)
	if err != nil {
		return ""
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid < 1000 || st.Uid > 60000 {
		return ""
	}
	u, err := user.LookupId(strconv.FormatUint(uint64(st.Uid), 10))
	if err != nil {
		return ""
	}
	name := strings.TrimSpace(u.Username)
	if name == "" || name == "root" || name == "nobody" || name == "nfsnobody" {
		return ""
	}
	return name
}
