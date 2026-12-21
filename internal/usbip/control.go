package usbip

// Request codes from USB 2.0 chapter 9 and the USB Printer Class specification.
const (
	reqGetStatus        = 0x00
	reqClearFeature     = 0x01
	reqGetDescriptor    = 0x06
	reqGetConfiguration = 0x08
	reqSetConfiguration = 0x09
	reqGetInterface     = 0x0a
	reqSetInterface     = 0x0b

	reqGetDeviceID   = 0x00
	reqGetPortStatus = 0x01
	reqSoftReset     = 0x02

	portStatusSelected = 0x18 // selected, no error, paper present
)

var zeroStatus = []byte{0, 0}

// handleControl answers a control request on endpoint 0 whose direction has
// already been checked. It returns the IN data, which the caller trims to
// wLength, or ok=false when the request must stall.
func (s *session) handleControl(setup []byte) (data []byte, ok bool, err error) {
	rt, req := setup[0], setup[1]
	value, index := be16le(setup[2:4]), be16le(setup[4:6])
	switch rt {
	case 0x80: // device, standard, IN
		switch req {
		case reqGetStatus:
			return zeroStatus, true, nil
		case reqGetConfiguration:
			return []byte{s.configValue()}, true, nil
		case reqGetDescriptor:
			d, found := descriptor(value)
			return d, found, nil
		}
	case 0x00: // device, standard, OUT
		if req == reqSetConfiguration {
			return s.setConfiguration(value)
		}
	case 0x81: // interface, standard, IN
		if req == reqGetInterface && index == 0 {
			return []byte{0}, true, nil
		}
	case 0x01: // interface, standard, OUT
		if req == reqSetInterface && index == 0 && value == 0 {
			return nil, true, nil
		}
	case 0x82: // endpoint, standard, IN
		if req == reqGetStatus && validEndpoint(index) {
			return zeroStatus, true, nil
		}
	case 0x02: // endpoint, standard, OUT
		if req == reqClearFeature && value == 0 && validEndpoint(index) {
			return nil, true, nil
		}
	case 0xa1: // interface, class, IN
		if index == 0 {
			switch req {
			case reqGetDeviceID:
				return deviceIDReply, true, nil
			case reqGetPortStatus:
				return []byte{portStatusSelected}, true, nil
			}
		}
	case 0x21: // interface, class, OUT
		if req == reqSoftReset && index == 0 {
			s.out = nil
			return nil, true, nil
		}
	}
	return nil, false, nil
}

// setConfiguration applies SET_CONFIGURATION. Value 0 drops device output and
// cancels parked IN requests; value 1 is the only configuration the device has.
func (s *session) setConfiguration(value uint16) ([]byte, bool, error) {
	switch value {
	case 0:
		s.configured = false
		s.out = nil
		return nil, true, s.cancelPending()
	case 1:
		s.configured = true
		return nil, true, nil
	}
	return nil, false, nil
}

func (s *session) configValue() byte {
	if s.configured {
		return 1
	}
	return 0
}

func validEndpoint(index uint16) bool {
	return index == epOut || index == 0x80|epIn
}

func descriptor(value uint16) ([]byte, bool) {
	typ, idx := value>>8, int(value&0xff)
	switch {
	case typ == 1 && idx == 0:
		return deviceDescriptor, true
	case typ == 2 && idx == 0:
		return configDescriptor, true
	case typ == 3 && idx < len(stringDescriptors):
		return stringDescriptors[idx], true
	}
	return nil, false
}
