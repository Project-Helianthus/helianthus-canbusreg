package canbusreg

import (
	"bytes"
	"testing"
)

func TestGreeMapSourcesResolveAgainstDictionary(t *testing.T) {
	for _, test := range []struct {
		name      string
		entries   []greeVRFMapEntry
		labelOnly int
	}{
		{name: "M94", entries: greeVRFMapM94Entries, labelOnly: 17},
		{name: "M115", entries: greeVRFMapM115Entries, labelOnly: 21},
	} {
		t.Run(test.name, func(t *testing.T) {
			labelOnly := 0
			for _, entry := range test.entries {
				kind, width := GreeVRFDictionaryByte, 1
				switch entry.sourceKind {
				case greeVRFSourceBit:
					kind = GreeVRFDictionaryBit
				case greeVRFSourceU16LEByteStream:
					width = 2
				case greeVRFSourceU8:
					// The profile reads each byte of these two documented identity values.
					if entry.sourceKey >= 0x1002 && entry.sourceKey <= 0x1005 {
						width = 2
					}
				default:
					t.Fatalf("row %d: unexpected source kind %d", entry.index, entry.sourceKind)
				}
				row := dictionaryRowFor(t, entry.sourceKey, kind, width)
				if row.LabelOnly {
					labelOnly++
				}
			}
			if labelOnly != test.labelOnly {
				t.Fatalf("label-only source rows = %d, want %d", labelOnly, test.labelOnly)
			}
		})
	}
}

func TestGreeCommandRegistersResolveAgainstDictionary(t *testing.T) {
	conflicts := map[int]uint16{0x14: 0x7304, 0x18: 0x7308, 0x1a: 0x730a, 0x2b: 0x71b5}
	labelOnly := 0
	for property, command := range greeVRFCommandRows {
		if command.kind == greeVRFCommandReserved || command.kind == greeVRFCommandUnsupportedWidth {
			if _, expected := conflicts[property]; expected {
				t.Fatalf("conflicting property %#x became unencodable", property)
			}
			continue
		}
		kind, width := GreeVRFDictionaryByte, 1
		typ, coordinate := byte(command.register>>8), byte(command.register)
		switch command.kind {
		case greeVRFCommandBool:
			if typ != 0x6f {
				t.Fatalf("boolean property %#x uses unexpected register type %#x", property, typ)
			}
			kind = GreeVRFDictionaryBit
			assertDictionaryCommandPayload(t, property, 0, []byte{coordinate, 0x01, 0})
			assertDictionaryCommandPayload(t, property, 1, []byte{coordinate, 0x01, 1})
		case greeVRFCommandU16LE:
			if typ != 0x73 {
				t.Fatalf("two-byte property %#x uses unexpected register type %#x", property, typ)
			}
			width = 2
			assertDictionaryCommandPayload(t, property, 0x5234, []byte{coordinate, 0x03, 0x34, 0x52})
		case greeVRFCommandU8:
		default:
			t.Fatalf("property %#x has unexpected command kind %d", property, command.kind)
		}
		row := dictionaryRowFor(t, command.register, kind, width)
		if expected, ok := conflicts[property]; ok && (command.register != expected || row.Conflict == "") {
			t.Errorf("property %#x: register %#04x needs the conflict at %#04x", property, command.register, expected)
		}
		if row.LabelOnly {
			labelOnly++
		}
	}
	if labelOnly != 16 {
		t.Fatalf("label-only command rows = %d, want 16", labelOnly)
	}
}

func dictionaryRowFor(t *testing.T, key uint16, kind GreeVRFDictionaryKind, width int) GreeVRFDictionaryRow {
	t.Helper()
	typ, coordinate := uint8(key>>8), uint16(uint8(key))
	for offset := 0; offset < width && offset <= int(coordinate); offset++ {
		row, ok := LookupGreeVRFDictionary(typ, coordinate-uint16(offset), kind)
		if ok && row.Width == width {
			return row
		}
	}
	t.Fatalf("key %#04x: no compatible dictionary row of kind %d and width %d", key, kind, width)
	return GreeVRFDictionaryRow{}
}

func assertDictionaryCommandPayload(t *testing.T, property int, value uint16, want []byte) {
	t.Helper()
	command, ok := EncodeGreeVRFCommand(0, 1, uint8(property), value)
	if !ok || !bytes.Equal(command.Data, want) {
		t.Errorf("property %#x value %#04x: encoded % x (ok %t), want % x", property, value, command.Data, ok, want)
	}
}
