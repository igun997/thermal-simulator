package usbip

import "encoding/binary"

// Control-phase constants. Integers in the USB/IP headers and the device
// struct are big-endian; USB descriptor and setup-packet fields are little-endian.
const (
	protoVersion = 0x0111

	opReqDevlist = 0x8005
	opRepDevlist = 0x0005
	opReqImport  = 0x8003
	opRepImport  = 0x0003

	opHdrLen     = 8
	busIDLen     = 32
	devStructLen = 312
	ifaceLen     = 4
)

// Operation status codes.
const (
	stOK      = 0x00
	stDevBusy = 0x02
	stNoDev   = 0x04
)

// URB messages are always urbHdrLen bytes; the basic header is the first 20.
const (
	urbCmdSubmit = 0x1
	urbCmdUnlink = 0x2
	urbRetSubmit = 0x3
	urbRetUnlink = 0x4
	urbHdrLen    = 48

	dirOut        = 0
	dirIn         = 1
	epOut         = 1          // bulk OUT endpoint number (address 0x01)
	epIn          = 2          // bulk IN endpoint number (address 0x82)
	noPacketCount = 0xffffffff // number_of_packets for non-isochronous transfers
)

// Negated errno values carried in RET_SUBMIT and RET_UNLINK status fields.
const (
	errNoDev     = -19
	errBusy      = -16
	errPipe      = -32
	errConnReset = -104
)

// Device identity presented to the client.
const (
	busID        = "1-1"
	busNum       = 1
	devNum       = 2
	devID        = busNum<<16 | devNum
	speedFull    = 2
	vendorID     = 0x1d6b
	productID    = 0x0104
	maxTransfer  = 1 << 20
	maxPendingIn = 8
	maxConns     = 16
)

func be16(b []byte) uint16   { return binary.BigEndian.Uint16(b) }
func be32(b []byte) uint32   { return binary.BigEndian.Uint32(b) }
func be16le(b []byte) uint16 { return binary.LittleEndian.Uint16(b) }

// putURBHeader writes the basic URB header: command, seqnum, devid, direction, endpoint.
func putURBHeader(b []byte, cmd, seq, devid, dir, ep uint32) {
	binary.BigEndian.PutUint32(b[0:], cmd)
	binary.BigEndian.PutUint32(b[4:], seq)
	binary.BigEndian.PutUint32(b[8:], devid)
	binary.BigEndian.PutUint32(b[12:], dir)
	binary.BigEndian.PutUint32(b[16:], ep)
}

// appendOpHeader appends an 8-byte operation header: version, code, status.
func appendOpHeader(b []byte, code, status uint32) []byte {
	b = binary.BigEndian.AppendUint16(b, protoVersion)
	b = binary.BigEndian.AppendUint16(b, uint16(code))
	return binary.BigEndian.AppendUint32(b, status)
}
