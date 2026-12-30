package bulk

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var openMapping = windows.NewLazySystemDLL("kernel32.dll").NewProc("OpenFileMappingW")

func OpenSlot(id string, create bool) *Slot {
	if !validID(id) {
		return nil
	}
	name, _ := windows.UTF16PtrFromString(`Local\srvx-` + id)
	const access = windows.FILE_MAP_READ | windows.FILE_MAP_WRITE
	var handle windows.Handle
	if create {
		user, err := windows.GetCurrentProcessToken().GetTokenUser()
		if err != nil {
			return nil
		}
		sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + user.User.Sid.String() + ")")
		if err != nil {
			return nil
		}
		sa := windows.SecurityAttributes{SecurityDescriptor: sd}
		sa.Length = uint32(unsafe.Sizeof(sa))
		handle, err = windows.CreateFileMapping(windows.InvalidHandle, &sa, windows.PAGE_READWRITE, 0, SlotSize, name)
		if err != nil {
			if handle != 0 {
				windows.CloseHandle(handle)
			}
			return nil
		}
	} else {
		h, _, _ := openMapping.Call(access, 0, uintptr(unsafe.Pointer(name)))
		if h == 0 {
			return nil
		}
		handle = windows.Handle(h)
	}
	addr, err := windows.MapViewOfFile(handle, access, 0, 0, SlotSize)
	if err != nil {
		windows.CloseHandle(handle)
		return nil
	}
	// MapViewOfFile returns an LPVOID encoded as a uintptr. The OS owns
	// this fixed-size region until UnmapViewOfFile, independently of Go GC.
	mapped := *(**[SlotSize]byte)(unsafe.Pointer(&addr))
	view := mapped[:]
	return &Slot{View: view, Close: func() { windows.UnmapViewOfFile(addr); windows.CloseHandle(handle) }}
}
