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

//go:embed growatt-bms-can-v104.json
var documents embed.FS

// GrowattLowVoltageBMSID is the family identifier of the Growatt low-voltage BMS
// CAN V1.04 family document.
const GrowattLowVoltageBMSID = "growatt-bms-can-v104"

const growattLowVoltageBMSDocument = GrowattLowVoltageBMSID + ".json"

func init() {
	if _, err := decode(growattLowVoltageBMSDocument, GrowattLowVoltageBMSID); err != nil {
		panic(err)
	}
}

// GrowattLowVoltageBMS returns the family record of the committed family
// document. Every call decodes the embedded document again, so a caller may
// change the returned record without changing any later one.
func GrowattLowVoltageBMS() catalog.Family {
	f, err := decode(growattLowVoltageBMSDocument, GrowattLowVoltageBMSID)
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
