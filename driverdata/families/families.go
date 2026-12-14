// Package families embeds the family documents the CAN driver declares and
// decodes each one into the SemReg family record.
package families

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/catalog"
)

//go:embed growatt-bms-can-v104.json growatt-bms-can-pcs.json growatt-bms-can-link.json
var documents embed.FS

// GrowattLowVoltageBMSID is the family identifier of the Growatt low-voltage BMS
// CAN V1.04 family document.
const GrowattLowVoltageBMSID = "growatt-bms-can-v104"

const (
	growattPCSID  = "growatt-bms-can-pcs"
	growattLINKID = "growatt-bms-can-link"
)

func init() {
	_ = GrowattLowVoltageBMS()
	_ = GrowattPCS()
	_ = GrowattLINK()
}

// GrowattLowVoltageBMS returns the family record of the committed family
// document. Every call decodes the embedded document again, so a caller may
// change the returned record without changing any later one.
func GrowattLowVoltageBMS() catalog.Family {
	return mustDecode(GrowattLowVoltageBMSID)
}

// GrowattPCS returns a fresh record for the configured Growatt PCS family.
func GrowattPCS() catalog.Family {
	return mustDecode(growattPCSID)
}

// GrowattLINK returns a fresh record for the configured Growatt LINK family.
func GrowattLINK() catalog.Family {
	return mustDecode(growattLINKID)
}

func mustDecode(id string) catalog.Family {
	f, err := decode(id+".json", id)
	if err != nil {
		panic(err)
	}
	return f
}

func decode(name, id string) (catalog.Family, error) {
	raw, err := documents.ReadFile(name)
	if err != nil {
		return catalog.Family{}, err
	}
	var f catalog.Family
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return catalog.Family{}, fmt.Errorf("family document %s: %w", name, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return catalog.Family{}, fmt.Errorf("family document %s: trailing data", name)
	}
	if f.FamilyID != id {
		return catalog.Family{}, fmt.Errorf("family document %s: family_id %q, want %q", name, f.FamilyID, id)
	}
	if err := f.Validate(); err != nil {
		return catalog.Family{}, fmt.Errorf("family document %s: %w", name, err)
	}
	return f, nil
}
