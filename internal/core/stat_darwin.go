package core

import (
	"encoding/binary"
	"io/fs"
	"math"
	"syscall"
	"unsafe"
)

const (
	sysGetattrlistbulk = 461         // package syscall has no name for it
	statPart           = math.MaxInt // one call reads a full folder
)

// statDir reads the attributes of all entries of a folder with getattrlistbulk(2). One lstat for each file
// is up to 80 times slower on an external exFAT disk. Entries with an error are not in the map.
func statDir(dir string) map[string]stat {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	defer syscall.Close(fd) //nolint:errcheck // it only reads
	const name, objType, modTime, errno, returned, dataLength = 0x1, 0x8, 0x400, 0x20000000, 0x80000000, 0x200
	attrs := struct {
		count, _                       uint16
		common, volume, dir, file, ext uint32
	}{count: 5, common: returned | name | errno | objType | modTime, file: dataLength}
	out, buf := map[string]stat{}, make([]byte, 64<<10)
	for {
		n, _, e := syscall.Syscall6(sysGetattrlistbulk, uintptr(fd), uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0)
		if e == syscall.EINTR {
			continue
		}
		if e != 0 || n == 0 {
			return out
		}
		// An entry: length, 5 words of returned attributes, then the attributes in the order of their bits, packed to 4 bytes.
		for b := buf; n > 0; n-- {
			entry := b[:binary.LittleEndian.Uint32(b)]
			b = b[len(entry):]
			common, file := binary.LittleEndian.Uint32(entry[4:]), binary.LittleEndian.Uint32(entry[16:])
			p := entry[24:]
			if common&(errno|name|objType|modTime) != name|objType|modTime {
				continue
			}
			at := binary.LittleEndian.Uint32(p)
			key := string(p[at : at+binary.LittleEndian.Uint32(p[4:])-1]) // without the 0 at the end
			s := stat{mode: fs.ModeIrregular, mtime: int64(binary.LittleEndian.Uint64(p[12:]))*1e9 + int64(binary.LittleEndian.Uint64(p[20:]))}
			switch binary.LittleEndian.Uint32(p[8:]) {
			case 1:
				if file&dataLength == 0 {
					continue
				}
				s.mode, s.size = 0, int64(binary.LittleEndian.Uint64(p[28:]))
			case 2:
				s.mode = fs.ModeDir
			}
			out[key] = s
		}
	}
}
