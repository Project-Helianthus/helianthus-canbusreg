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

//go:embed growatt-bms-can-v104.json growatt-bms-can-v108.json growatt-bms-can-common.json
//go:embed growatt-bms-can-monitor.json growatt-bms-can-pcs.json growatt-bms-can-link.json
//go:embed gree-vrf-can.json
var documents embed.FS

// GrowattLowVoltageBMSID is the family identifier of the Growatt low-voltage BMS
// CAN V1.04 family document.
const GrowattLowVoltageBMSID = "growatt-bms-can-v104"

const (
	growattV108ID    = "growatt-bms-can-v108"
	growattCommonID  = "growatt-bms-can-common"
	growattMonitorID = "growatt-bms-can-monitor"
	growattPCSID     = "growatt-bms-can-pcs"
	growattLINKID    = "growatt-bms-can-link"
	greeVRFID        = "gree-vrf-can"
)

func init() {
	_ = GrowattLowVoltageBMS()
	_ = GrowattV108()
	_ = GrowattCommon()
	_ = GrowattMonitor()
	_ = GrowattPCS()
	_ = GrowattLINK()
	_ = GreeVRF()
}

// GrowattLowVoltageBMS returns the family record of the committed family
// document. Every call decodes the embedded document again, so a caller may
// change the returned record without changing any later one.
func GrowattLowVoltageBMS() catalog.Family {
	return mustDecode(GrowattLowVoltageBMSID)
}

// GrowattV108 returns a fresh record for the configured Growatt V1.08 family.
func GrowattV108() catalog.Family {
	return mustDecode(growattV108ID)
}

// GrowattCommon returns a fresh record for the separately selected Growatt
// common projection family.
func GrowattCommon() catalog.Family {
	return mustDecode(growattCommonID)
}

// GrowattMonitor returns a fresh record for the configured Growatt addressed
// monitor family.
func GrowattMonitor() catalog.Family {
	return mustDecode(growattMonitorID)
}

// GrowattPCS returns a fresh record for the configured Growatt PCS family.
func GrowattPCS() catalog.Family {
	return mustDecode(growattPCSID)
}

// GrowattLINK returns a fresh record for the configured Growatt LINK family.
func GrowattLINK() catalog.Family {
	return mustDecode(growattLINKID)
}

// GreeVRF returns a fresh record for the configured Gree VRF family.
func GreeVRF() catalog.Family {
	return mustDecode(greeVRFID)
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
