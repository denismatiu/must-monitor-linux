package monitor

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"

	"go.bug.st/serial"
)

// Opener opens the port to the inverter; desc is shown on the dashboard.
type Opener func() (p Port, desc string, err error)

// Inverter talks to the inverter, one request at a time.
type Inverter struct {
	open  Opener
	state *State

	mu   sync.Mutex
	port Port
}

// poll reads all registers, opening the port if needed.
func (inv *Inverter) poll() (Values, error) {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	if inv.port == nil {
		p, desc, err := inv.open()
		if err != nil {
			return nil, err
		}
		inv.port = p
		inv.state.Set(func(l *Live) { l.Device = desc })
	}
	out := Values{}
	data, err := readHolding(inv.port, modbusSlave, invStart, invCount)
	if err != nil {
		return nil, err
	}
	decodeRegs(inverterRegs, inverterEnergyRegs, invStart, data, out)

	// The PV controller is separate and may not answer: that must not hide the rest.
	data, err = readHolding(inv.port, modbusSlave, chgStart, chgCount)
	if err != nil && !isModbusErr(err) {
		return nil, err
	}
	chargerError := ""
	if err != nil {
		chargerError = err.Error()
	} else {
		decodeRegs(chargerRegs, chargerEnergyRegs, chgStart, data, out)
	}
	inv.state.Set(func(l *Live) { l.ChargerError = chargerError })
	return out, nil
}

func (inv *Inverter) raw(addr, count int) ([]uint16, error) {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	if inv.port == nil {
		return nil, errors.New("port not open")
	}
	return readHolding(inv.port, modbusSlave, addr, count)
}

func (inv *Inverter) close() {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	if inv.port != nil {
		inv.port.Close()
		inv.port = nil
	}
	inv.state.Set(func(l *Live) { l.Device = "" })
}

// usbSerialVendors are makers of USB-serial chips found in inverter cables, most likely first.
var usbSerialVendors = []struct{ id, name string }{
	{"1a86", "CH340"}, {"10c4", "CP210x"}, {"067b", "PL2303"}, {"0403", "FTDI"},
}

type serialCandidate struct {
	path, desc string
	rank       int
}

// findSerialPorts lists USB-serial adapters with known chips, using sysfs.
func findSerialPorts(sysRoot string) []serialCandidate {
	ttys, _ := filepath.Glob(filepath.Join(sysRoot, "class/tty/ttyUSB*"))
	var out []serialCandidate
	for _, tty := range ttys {
		// device -> .../<usb device>/<usb interface>/ttyUSB0; the ids are in the usb device
		dev, err := filepath.EvalSymlinks(filepath.Join(tty, "device"))
		if err != nil {
			continue
		}
		usb := filepath.Dir(filepath.Dir(dev))
		vid, pid := sysAttr(usb, "idVendor"), sysAttr(usb, "idProduct")
		for rank, v := range usbSerialVendors {
			if v.id == vid {
				path := "/dev/" + filepath.Base(tty)
				out = append(out, serialCandidate{path, fmt.Sprintf("%s %s:%s (%s)", v.name, vid, pid, path), rank})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b serialCandidate) int { return cmp.Compare(a.rank, b.rank) })
	return out
}

// serialOpener opens path, or with an empty path finds the adapter itself. If there are several
// adapters, every reopening (after the previous one failed to answer) tries the next one.
func serialOpener(path string) Opener {
	attempt := 0
	return func() (Port, string, error) {
		c := serialCandidate{path: path, desc: path}
		if path == "" {
			found := findSerialPorts("/sys")
			if len(found) == 0 {
				return nil, "", errors.New("USB serial device not found")
			}
			c = found[attempt%len(found)]
			attempt++
		}
		p, err := serial.Open(c.path, &serial.Mode{BaudRate: baudRate, DataBits: 8, Parity: serial.NoParity, StopBits: serial.OneStopBit})
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", c.path, err)
		}
		return p, c.desc, nil
	}
}
