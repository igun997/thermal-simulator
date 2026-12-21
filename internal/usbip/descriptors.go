package usbip

import (
	"encoding/binary"
	"unicode/utf16"
)

// Standard USB descriptors for the printer. Multi-byte fields are little-endian.
var deviceDescriptor = []byte{
	18, 1, // bLength, bDescriptorType (device)
	0x10, 0x01, // bcdUSB 1.10
	0, 0, 0, // class, subclass, protocol (defined per interface)
	8,          // bMaxPacketSize0
	0x6b, 0x1d, // idVendor
	0x04, 0x01, // idProduct
	0x00, 0x01, // bcdDevice 1.00
	1, 2, 3, // iManufacturer, iProduct, iSerialNumber
	1, // bNumConfigurations
}

var configDescriptor = []byte{
	9, 2, 32, 0, 1, 1, 0, 0xC0, 50, // configuration: 32 bytes total, 1 interface, self-powered, 100 mA
	9, 4, 0, 0, 2, 7, 1, 2, 0, // interface 0: 2 endpoints, printer class 7/1/2
	7, 5, 0x01, 2, 64, 0, 0, // bulk OUT, endpoint 1
	7, 5, 0x82, 2, 64, 0, 0, // bulk IN, endpoint 2
}

// printerInterface is the interface entry that follows the device struct in a DEVLIST reply.
var printerInterface = [ifaceLen]byte{7, 1, 2, 0}

var stringDescriptors = [][]byte{
	{4, 3, 0x09, 0x04}, // supported language: English (US)
	stringDescriptor("Simulator"),
	stringDescriptor("Thermal Printer"),
	stringDescriptor("0001"),
}

const deviceIDText = "MFG:Simulator;MDL:Thermal Printer;CMD:ESC/POS;CLS:PRINTER;"

// deviceIDReply answers GET_DEVICE_ID: a big-endian length that counts itself, then the IEEE 1284 string.
var deviceIDReply = func() []byte {
	n := len(deviceIDText) + 2
	return append([]byte{byte(n >> 8), byte(n)}, deviceIDText...)
}()

const devicePath = "/sys/devices/platform/thermal-simulator/usb1/1-1"

// stringDescriptor encodes s as a UTF-16LE USB string descriptor.
func stringDescriptor(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 2+2*len(u))
	b[0], b[1] = byte(len(b)), 3
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[2+2*i:], c)
	}
	return b
}

// deviceStruct builds the usbip_usb_device record used by DEVLIST and IMPORT replies.
func deviceStruct() []byte {
	b := make([]byte, devStructLen)
	copy(b[0:256], devicePath)
	copy(b[256:288], busID)
	binary.BigEndian.PutUint32(b[288:], busNum)
	binary.BigEndian.PutUint32(b[292:], devNum)
	binary.BigEndian.PutUint32(b[296:], speedFull)
	binary.BigEndian.PutUint16(b[300:], vendorID)
	binary.BigEndian.PutUint16(b[302:], productID)
	binary.BigEndian.PutUint16(b[304:], 0x0100) // bcdDevice
	b[309] = 1                                  // bConfigurationValue
	b[310] = 1                                  // bNumConfigurations
	b[311] = 1                                  // bNumInterfaces
	return b
}
