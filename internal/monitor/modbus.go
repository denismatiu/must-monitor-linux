package monitor

import (
	"errors"
	"fmt"
	"io"
	"time"
)

// Port is the part of a serial port the Modbus client needs. Read returns 0, nil on timeout.
type Port interface {
	io.ReadWriteCloser
	SetReadTimeout(t time.Duration) error
}

// ModbusError is a protocol-level failure (timeout, bad CRC…): the port itself is still usable.
type ModbusError struct{ msg string }

func (e *ModbusError) Error() string { return e.msg }

func modbusErr(format string, a ...any) error { return &ModbusError{fmt.Sprintf(format, a...)} }

func isModbusErr(err error) bool {
	var m *ModbusError
	return errors.As(err, &m)
}

const modbusTimeout = 1500 * time.Millisecond

func crc16(data []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range data {
		crc ^= uint16(b)
		for range 8 {
			if crc&1 != 0 {
				crc = crc>>1 ^ 0xA001
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}

// readHolding reads count holding registers starting at addr (function 3).
func readHolding(p Port, slave byte, addr, count int) ([]uint16, error) {
	req := []byte{slave, 3, byte(addr >> 8), byte(addr), byte(count >> 8), byte(count)}
	crc := crc16(req)
	req = append(req, byte(crc), byte(crc>>8))

	// Drop leftovers of a previous (late) answer; bounded, in case the device never stops talking.
	tmp := make([]byte, 1024)
	if err := p.SetReadTimeout(30 * time.Millisecond); err != nil {
		return nil, err
	}
	for end := time.Now().Add(500 * time.Millisecond); time.Now().Before(end); {
		n, err := p.Read(tmp)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			break
		}
	}
	if _, err := p.Write(req); err != nil {
		return nil, err
	}

	if err := p.SetReadTimeout(200 * time.Millisecond); err != nil {
		return nil, err
	}
	expected := 5 + count*2
	resp := make([]byte, 0, expected)
	for end := time.Now().Add(modbusTimeout); len(resp) < expected && time.Now().Before(end); {
		n, err := p.Read(tmp)
		if err != nil {
			return nil, err
		}
		resp = append(resp, tmp[:min(n, expected-len(resp))]...)
		if len(resp) >= 5 && resp[1]&0x80 != 0 {
			return nil, modbusErr("modbus exception code %d", resp[2])
		}
	}
	if len(resp) < expected {
		return nil, modbusErr("timeout: got %d of %d bytes", len(resp), expected)
	}
	if resp[0] != slave || resp[1] != 3 || int(resp[2]) != count*2 {
		return nil, modbusErr("bad response header")
	}
	c := crc16(resp[:expected-2])
	if resp[expected-2] != byte(c) || resp[expected-1] != byte(c>>8) {
		return nil, modbusErr("bad crc")
	}
	out := make([]uint16, count)
	for i := range out {
		out[i] = uint16(resp[3+2*i])<<8 | uint16(resp[4+2*i])
	}
	return out, nil
}
