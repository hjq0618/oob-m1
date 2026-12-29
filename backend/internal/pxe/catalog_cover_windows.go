//go:build windows

package pxe

import (
	"encoding/hex"
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

// Windows 上驱动签名目录（.cat）是 PKCS#7 目录：每个成员以「文件哈希的十六进制串」为名。
// drvload / DISM 加载 INF 时不是「有 .cat 就行」，而是要求该 cat 的成员表里存在这个 INF 的哈希，
// 否则一律报 0xE000022F（第三方 INF 无数字签名信息）。
// 这里用 CryptCAT 系列 API 直接读成员表，按哈希判定覆盖关系。

var (
	wintrustDLL = syscall.NewLazyDLL("wintrust.dll")
	kernel32DLL = syscall.NewLazyDLL("kernel32.dll")

	procCatAdminAcquireContext = wintrustDLL.NewProc("CryptCATAdminAcquireContext")
	procCatAdminReleaseContext = wintrustDLL.NewProc("CryptCATAdminReleaseContext")
	procCatAdminCalcHash       = wintrustDLL.NewProc("CryptCATAdminCalcHashFromFileHandle")
	procCatOpen                = wintrustDLL.NewProc("CryptCATOpen")
	procCatClose               = wintrustDLL.NewProc("CryptCATClose")
	procCatEnumMember          = wintrustDLL.NewProc("CryptCATEnumerateMember")
	procCreateFileW            = kernel32DLL.NewProc("CreateFileW")
	procCloseHandle            = kernel32DLL.NewProc("CloseHandle")
)

type catGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

// 驱动目录使用的 crypt32 子系统 GUID。
var catDriverSubsystem = catGUID{
	Data1: 0xF750E6C3, Data2: 0x38EE, Data3: 0x11D1,
	Data4: [8]byte{0x85, 0xE5, 0x00, 0xC0, 0x4F, 0xC2, 0x95, 0xEE},
}

// CRYPTCAT_MEMBER 前段字段（amd64 对齐）；只用到 pwszP7File。
type cryptCATMember struct {
	cbStruct        uint32
	dwPublicVersion uint32
	pwszP7File      *uint16
}

const (
	catOpenExisting = 0x00001000
	catOpenNoMsg    = 0x00002000
)

// catalogCoversFile 判断 cat 的成员表里是否含 target 的哈希。
// ok=false 表示无法完成判定（cat 打不开 / 目标不可读），调用方应降级而不要误判。
func catalogCoversFile(catPath, targetPath string) (covered bool, ok bool) {
	var admin uintptr
	sub := catDriverSubsystem
	if r, _, _ := procCatAdminAcquireContext.Call(uintptr(unsafe.Pointer(&admin)), uintptr(unsafe.Pointer(&sub)), 0); r == 0 || admin == 0 {
		return false, false
	}
	defer procCatAdminReleaseContext.Call(admin, 0)

	hash, herr := catFileHash(admin, targetPath)
	if herr != nil {
		return false, false
	}
	want := strings.ToUpper(hex.EncodeToString(hash))

	cp, err := syscall.UTF16PtrFromString(catPath)
	if err != nil {
		return false, false
	}
	h, _, _ := procCatOpen.Call(uintptr(unsafe.Pointer(cp)), uintptr(catOpenExisting|catOpenNoMsg), 0, 0, 0)
	if h == 0 {
		return false, false
	}
	defer procCatClose.Call(h)

	var prev uintptr
	members := 0
	for i := 0; i < 512; i++ {
		m, _, _ := procCatEnumMember.Call(h, prev)
		if m == 0 {
			break
		}
		members++
		// CryptCATEnumerateMember 返回的是成员指针，但 LazyProc.Call 只能给 uintptr；
		// 直接 unsafe.Pointer(uintptr) 会触发 vet unsafeptr，这里用指针存储规避。
		var mptr *cryptCATMember
		*(*uintptr)(unsafe.Pointer(&mptr)) = m
		mm := mptr
		if mm.pwszP7File != nil {
			name := syscall.UTF16ToString(unsafe.Slice(mm.pwszP7File, 512))
			if strings.EqualFold(name, want) {
				return true, true
			}
		}
		prev = m
	}
	// 一个成员都读不出来，说明这个文件不是可用的签名目录（或格式不认识）：
	// 交回调用方降级，别据此判驱动包不可用。
	if members == 0 {
		return false, false
	}
	return false, true
}

// catFileHash 用 CryptCAT 的算法算文件哈希（与 cat 成员名同源）。
func catFileHash(admin uintptr, path string) ([]byte, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, _, cerr := procCreateFileW.Call(uintptr(unsafe.Pointer(p)), 0x80000000, 1, 0, 3, 0, 0)
	if h == uintptr(syscall.InvalidHandle) || h == 0 {
		return nil, fmt.Errorf("open %s: %v", path, cerr)
	}
	defer procCloseHandle.Call(h)

	var size uint32
	procCatAdminCalcHash.Call(h, uintptr(unsafe.Pointer(&size)), 0, 0)
	if size == 0 || size > 128 {
		return nil, fmt.Errorf("hash size %d", size)
	}
	buf := make([]byte, size+16)
	if r, _, e := procCatAdminCalcHash.Call(h, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&buf[0])), 0); r == 0 {
		return nil, fmt.Errorf("calc hash %s: %v", path, e)
	}
	return buf[:size], nil
}
