package gui

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ole32               = windows.NewLazySystemDLL("ole32.dll")
	shell32             = windows.NewLazySystemDLL("shell32.dll")
	oCreateInstance     = ole32.NewProc("CoCreateInstance")
	sCreateItemFromName = shell32.NewProc("SHCreateItemFromParsingName")
	fileOpenDialogCLSID = windows.GUID{Data1: 0xdc1c5a9c, Data2: 0xe88a, Data3: 0x4dde, Data4: [8]byte{0xa5, 0xa1, 0x60, 0xf8, 0x2a, 0x20, 0xae, 0xf7}}
	fileOpenDialogIID   = windows.GUID{Data1: 0xd57c7288, Data2: 0xd4ad, Data3: 0x4768, Data4: [8]byte{0xbe, 0x02, 0x9d, 0x96, 0x95, 0x32, 0xd9, 0x60}}
	shellItemIID        = windows.GUID{Data1: 0x43826d1e, Data2: 0xe718, Data3: 0x42ee, Data4: [8]byte{0xbc, 0x55, 0xa1, 0xe2, 0x61, 0xc3, 0x7b, 0xfe}}
)

// Slots follow the IFileOpenDialog and IShellItem interface definitions,
// including the inherited IUnknown and IModalWindow methods.
type folderDialog struct{ vtbl *folderDialogVtbl }
type folderDialogVtbl struct {
	queryInterface, addRef, release, show                              uintptr
	setFileTypes, setFileTypeIndex, getFileTypeIndex, advise, unadvise uintptr
	setOptions, getOptions, setDefaultFolder, setFolder                uintptr
	getFolder, getCurrentSelection, setFileName, getFileName           uintptr
	setTitle, setOKButtonLabel, setFileNameLabel, getResult            uintptr
}

type shellItem struct{ vtbl *shellItemVtbl }
type shellItemVtbl struct {
	queryInterface, addRef, release, bindToHandler, getParent, getDisplayName uintptr
}

func comError(code uintptr, operation string) error {
	if int32(code) >= 0 {
		return nil
	}
	return fmt.Errorf("%s: HRESULT 0x%08x", operation, uint32(code))
}

// pickFolder is a user-invoked Win32 folder picker. It never opens in response
// to a run changing state. An empty successful result means user cancellation.
func pickFolder(owner uintptr, initial string) (string, error) {
	const (
		apartmentThreaded = 2
		inProcServer      = 1
		pickFolders       = 0x00000020
		forceFileSystem   = 0x00000040
		pathMustExist     = 0x00000800
		fileSystemPath    = 0x80058000
		hresultCancel     = 0x800704c7
	)
	if err := windows.CoInitializeEx(0, apartmentThreaded); err != nil && !errors.Is(err, syscall.Errno(1)) { // S_FALSE is also success.
		return "", err
	}
	defer windows.CoUninitialize()

	var dialog *folderDialog
	hr, _, _ := oCreateInstance.Call(uintptr(unsafe.Pointer(&fileOpenDialogCLSID)), 0, inProcServer,
		uintptr(unsafe.Pointer(&fileOpenDialogIID)), uintptr(unsafe.Pointer(&dialog)))
	if err := comError(hr, "open folder picker"); err != nil {
		return "", err
	}
	self := uintptr(unsafe.Pointer(dialog))
	defer syscall.SyscallN(dialog.vtbl.release, self)

	var options uint32
	hr, _, _ = syscall.SyscallN(dialog.vtbl.getOptions, self, uintptr(unsafe.Pointer(&options)))
	if err := comError(hr, "get folder options"); err != nil {
		return "", err
	}
	hr, _, _ = syscall.SyscallN(dialog.vtbl.setOptions, self, uintptr(options|pickFolders|forceFileSystem|pathMustExist))
	if err := comError(hr, "set folder options"); err != nil {
		return "", err
	}
	syscall.SyscallN(dialog.vtbl.setTitle, self, uintptr(unsafe.Pointer(wide("选择输出目录"))))
	if initial != "" {
		var folder *shellItem
		hr, _, _ = sCreateItemFromName.Call(uintptr(unsafe.Pointer(wide(initial))), 0,
			uintptr(unsafe.Pointer(&shellItemIID)), uintptr(unsafe.Pointer(&folder)))
		if int32(hr) >= 0 {
			syscall.SyscallN(dialog.vtbl.setFolder, self, uintptr(unsafe.Pointer(folder)))
			syscall.SyscallN(folder.vtbl.release, uintptr(unsafe.Pointer(folder)))
		}
	}
	hr, _, _ = syscall.SyscallN(dialog.vtbl.show, self, owner)
	if uint32(hr) == hresultCancel {
		return "", nil
	}
	if err := comError(hr, "show folder picker"); err != nil {
		return "", err
	}
	var item *shellItem
	hr, _, _ = syscall.SyscallN(dialog.vtbl.getResult, self, uintptr(unsafe.Pointer(&item)))
	if err := comError(hr, "get selected folder"); err != nil {
		return "", err
	}
	defer syscall.SyscallN(item.vtbl.release, uintptr(unsafe.Pointer(item)))
	var path *uint16
	hr, _, _ = syscall.SyscallN(item.vtbl.getDisplayName, uintptr(unsafe.Pointer(item)), fileSystemPath, uintptr(unsafe.Pointer(&path)))
	if err := comError(hr, "read selected folder"); err != nil {
		return "", err
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(path))
	return windows.UTF16PtrToString(path), nil
}
