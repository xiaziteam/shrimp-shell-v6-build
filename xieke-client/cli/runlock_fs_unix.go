//go:build !windows

package main

import "syscall"

// lockFSProblem 直接拒绝网络/特殊文件系统：NFSv3 没有 lockd 会 ENOLCK，
// macOS 网络盘可能 ENOTSUP，FUSE 与安卓 sdcardfs 会"静默假成功"。
// 这三种表现都会让判活失真（双启/误杀），所以宁可在启动前就报清楚，
// 也不要等 stop 卡死再来查。
//
// 判定用 magic number，不做外部命令扫描（stat -f 会受 PATH 影响且更慢）。
func lockFSProblem(dir string) string {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return ""
	}
	switch uint64(uint32(st.Type)) {
	case 0x6969: // linux NFS_SUPER_MAGIC
		return "NFS"
	case 0xFF534D42: // linux CIFS_MAGIC_NUMBER
		return "CIFS"
	case 0x517B: // linux SMB_SUPER_MAGIC
		return "SMB"
	case 0x65735546: // linux FUSE_SUPER_MAGIC
		return "FUSE"
	case 0x6E6673: // darwin nfs
		return "NFS"
	case 0x534D42: // darwin smbfs
		return "SMB"
	case 0x61667073: // darwin afpfs
		return "AFP"
	}
	return ""
}
