package driver

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"unicode/utf8"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/bms"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/gree"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/link"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/pcs"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"
)

// PortalContribution describes the semantic read groups of one planned instance.
// The host supplies the page lifecycle. The Portal reads observations from the
// resource snapshot on overview cards and from the lens result on lens cards.
func (f *Factory) PortalContribution(key semdriver.InstanceKey) ([]byte, error) {
	f.mu.Lock()
	cfg, planned := f.planned[key]
	f.mu.Unlock()
	if !planned {
		return nil, fmt.Errorf("no CAN presentation for instance %q", key)
	}
	groups := make(portalReadGroups)
	if cfg.Options.Profile == ProfileGree {
		groups.addGree(key, cfg.Options.Units)
	} else if err := groups.addStorage(key, cfg); err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		return nil, fmt.Errorf("instance %q has no applicable CAN presentation fields", key)
	}
	return groups.marshal(key, cfg.Options.Profile)
}

type portalLabel struct {
	Key     string `json:"key"`
	Default string `json:"default"`
}

type portalGroup struct {
	ID       string      `json:"id"`
	Label    portalLabel `json:"label"`
	Resource string      `json:"resource_context"`
	Order    int         `json:"order"`
}

type portalField struct {
	ID         string               `json:"id"`
	Group      string               `json:"group"`
	Label      portalLabel          `json:"label"`
	Ref        semreg.DefinitionRef `json:"ref"`
	Service    semreg.DefinitionRef `json:"service_ref"`
	Capability semreg.DefinitionRef `json:"capability_ref"`
	Unit       semreg.DefinitionRef `json:"unit_ref"`
	Order      int                  `json:"order"`
}

type portalView struct {
	ID            string      `json:"id"`
	Group         string      `json:"group"`
	Label         portalLabel `json:"label"`
	Renderer      string      `json:"renderer"`
	Slot          string      `json:"slot"`
	Lens          string      `json:"lens,omitempty"`
	FieldIDs      []string    `json:"field_ids"`
	DiagnosticIDs []string    `json:"diagnostic_ids"`
	Order         int         `json:"order"`
}

type portalReadGroup struct {
	label  string
	lens   string
	fields map[semreg.DefinitionID]portalField
}

type portalReadGroups map[string]portalReadGroup

// These are display labels for the quantity bindings exposed by this page.
var portalReadLabels = map[semreg.DefinitionID]string{
	"thermal.measurement.air_temperature":                     "Air temperature",
	"thermal.setpoint.temperature_setpoint":                   "Temperature setpoint",
	"thermal.measurement.humidity":                            "Relative humidity",
	"thermal.measurement.outdoor_air_temperature":             "Outdoor air temperature",
	"thermal.measurement.refrigerant_high_side_pressure":      "High-side refrigerant pressure",
	"thermal.measurement.refrigerant_low_side_pressure":       "Low-side refrigerant pressure",
	"thermal.measurement.refrigerant_condensing_temperature":  "Refrigerant condensing temperature",
	"thermal.measurement.refrigerant_evaporating_temperature": "Refrigerant evaporating temperature",
	"storage.pack.voltage":                                    "Pack voltage",
	"storage.pack.current":                                    "Pack current",
	"storage.pack.power":                                      "Pack power",
	"storage.temperature.pack":                                "Pack temperature",
	"storage.state.soc":                                       "State of charge",
	"storage.state.soh":                                       "State of health",
	"storage.state.cycle_count":                               "Cycle count",
	"storage.limit.charge_current":                            "Charge current limit",
	"storage.limit.discharge_current":                         "Discharge current limit",
	"storage.capacity.full_charge":                            "Full charge capacity",
	"storage.capacity.remaining":                              "Remaining capacity",
}

func (g portalReadGroups) add(resource, label, lens string, field, service, capability semreg.DefinitionRef, unit semreg.DefinitionID) {
	name := portalReadLabels[field.ID]
	if name == "" {
		return
	}
	group, ok := g[resource]
	if !ok {
		group = portalReadGroup{label: label, lens: lens, fields: make(map[semreg.DefinitionID]portalField)}
		g[resource] = group
	}
	group.fields[field.ID] = portalField{
		Label: portalLabel{Key: string(field.ID), Default: name},
		Ref:   portalDefinition(field.Pack, field.ID), Service: portalDefinition(service.Pack, service.ID),
		Capability: portalDefinition(capability.Pack, capability.ID), Unit: portalDefinition(field.Pack, unit),
	}
}

func portalDefinition(pack semreg.PackRef, id semreg.DefinitionID) semreg.DefinitionRef {
	return semreg.DefinitionRef{Pack: pack, ID: id, Version: pack.Version}
}

func (g portalReadGroups) marshal(key semdriver.InstanceKey, profile Profile) ([]byte, error) {
	const maxViews = 64
	groups := make([]portalGroup, 0, len(g))
	views := make([]portalView, 0, len(g))
	fields := make([]portalField, 0)
	resources := make([]string, 0, len(g))
	viewCount := len(g)
	for resource, group := range g {
		resources = append(resources, resource)
		if _, hasTemperature := group.fields["storage.temperature.pack"]; hasTemperature && len(group.fields) > 1 {
			viewCount++
		}
	}
	// When mixed pack groups would exceed the view limit, their overview
	// tables also carry temperature so every group and field still fits.
	separatePackTemperature := viewCount <= maxViews
	slices.Sort(resources)
	for _, resource := range resources {
		group := g[resource]
		id := "group-" + strconv.Itoa(len(groups)+1)
		if !utf8.ValidString(resource) || utf8.RuneCountInString(resource) > 128 {
			return nil, fmt.Errorf("instance %q has a resource context outside the Portal identifier contract", key)
		}
		label := portalLabel{Key: resource, Default: group.label}
		groups = append(groups, portalGroup{ID: id, Label: label, Resource: resource, Order: len(groups)})
		refs := make([]semreg.DefinitionID, 0, len(group.fields))
		for ref := range group.fields {
			refs = append(refs, ref)
		}
		slices.Sort(refs)
		lensView := portalView{
			ID: id + ".readings", Group: id, Label: label, Renderer: "field_table",
			Slot: "lens", Lens: group.lens, DiagnosticIDs: []string{},
		}
		overviewView := lensView
		overviewView.ID, overviewView.Slot, overviewView.Lens = id+".overview", "native_diagnostics", ""
		packTemperatureInOverview := !separatePackTemperature && len(refs) > 1
		for _, ref := range refs {
			field := group.fields[ref]
			field.ID, field.Group, field.Order = id+"."+string(ref), id, len(fields)
			fields = append(fields, field)
			if group.lens == "lens.equipment_composition" && (ref != "storage.temperature.pack" || packTemperatureInOverview) {
				overviewView.FieldIDs = append(overviewView.FieldIDs, field.ID)
			} else {
				lensView.FieldIDs = append(lensView.FieldIDs, field.ID)
			}
		}
		for _, view := range []portalView{lensView, overviewView} {
			if len(view.FieldIDs) != 0 {
				view.Order = len(views)
				views = append(views, view)
			}
		}
	}
	if len(groups) > 64 || len(views) > maxViews || len(fields) > 512 {
		return nil, fmt.Errorf("instance %q exceeds the Portal collection limits", key)
	}
	manifestVersion := "1.0.1"
	if profile != ProfileGree {
		manifestVersion = "1.0.2"
	}
	data, err := json.Marshal(map[string]any{
		"contract":    "helianthus.gateway.portal-contribution/v1",
		"manifest_id": "canbusreg." + string(profile), "manifest_version": manifestVersion,
		"contributor": map[string]any{
			"driver_id":       key,
			"native_contract": map[string]string{"owner": string(Kind), "contract": "native.can", "version": "1.0.0"},
		},
		"requires": map[string]any{
			"semantic_kernel": "helianthus.semantic.kernel/v1", "packs": []semreg.PackRef{fields[0].Ref.Pack},
		},
		"groups": groups, "fields": fields, "views": views,
		"actions": []struct{}{}, "diagnostics": []struct{}{},
	})
	if len(data) > 256*1024 {
		return nil, fmt.Errorf("instance %q exceeds the Portal manifest size limit", key)
	}
	return data, err
}

func (g portalReadGroups) addGree(key semdriver.InstanceKey, units GreeUnits) {
	pack := semreg.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}
	for _, row := range gree.ReadRows() {
		if portalReadLabels[row.Field] == "" {
			continue
		}
		field := portalDefinition(pack, row.Field)
		service := portalDefinition(pack, semreg.DefinitionID("thermal.service."+row.Subject))
		capability := portalDefinition(pack, semreg.DefinitionID("thermal.capability.read."+row.Subject))
		lens := "lens.thermal"
		if row.Subject == "refrigerant_circuit" {
			lens = "lens.hydraulic"
		}
		add := func(identity IdentityKey, label string) {
			if id, err := identity.resourceID(); err == nil {
				g.add(string(id), label, lens, field, service, capability, row.Unit)
			}
		}
		for _, unit := range units {
			if !greeUnitSupplies(unit.Unit, row) {
				continue
			}
			switch {
			case row.Field == gree.ZoneHumidity:
				if zone := unit.humidityZone(row.Point); zone != nil && zone.Priority != nil {
					add(ZoneKey("", key, zone.Zone), zone.Zone)
				}
			case row.Subject == "zone":
				for _, zone := range unit.Zones {
					if zone.Priority != nil {
						add(ZoneKey("", key, zone.Zone), zone.Zone)
					}
				}
			case row.Subject == "system":
				if system := unit.System; system != nil && system.Priority != nil {
					add(SystemKey("", key, system.System), system.System)
				}
			case row.Subject == "refrigerant_circuit":
				if circuit := unit.RefrigerantCircuit; circuit != nil && circuit.Priority != nil {
					add(CircuitKey("", key, circuit.Circuit), circuit.Circuit)
				}
			}
		}
	}
}

// greeUnitSupplies reports whether a unit at this coordinate can supply the
// row: its coordinate admits the class of the row, and a master row is read
// only from the master outdoor unit.
func greeUnitSupplies(unit uint8, row gree.ReadBinding) bool {
	for _, class := range []canbusreg.GreeVRFDeviceClass{
		canbusreg.GreeVRFOutdoorUnit, canbusreg.GreeVRFIndoorUnit, canbusreg.GreeVRFHotWaterUnit, canbusreg.GreeVRFWaterTank,
	} {
		identity := canbusreg.GreeVRFDeviceIdentity{Class: class, Unit: unit}
		// A coordinate outside the range of the class has no display number.
		if row.Class != 0 && row.Class != class || identity.DisplayNumber() == 0 {
			continue
		}
		if !row.Master {
			return true
		}
		if master, ok := identity.OutdoorRegisterUnit(true); ok && unit == master {
			return true
		}
	}
	return false
}

func (g portalReadGroups) addPack(resource string, key semdriver.InstanceKey, bindings []roweval.BindingRow) {
	for _, b := range bindings {
		if b.SubjectRole == "pack" && b.Read != nil {
			// Equipment composition reaches packs and carries their diagnostic
			// temperature. The overview reads energy fields from the snapshot.
			g.add(resource, "Battery pack ("+string(key)+")", "lens.equipment_composition", b.Read.Fact, b.Service, b.Capability, b.Read.Unit)
		}
	}
}

func (g portalReadGroups) addStorage(key semdriver.InstanceKey, cfg InstanceConfig) error {
	var bindings []roweval.BindingRow
	switch cfg.Options.Profile {
	case ProfileV104:
		bindings = bms.V104PublicationBindings()
	case ProfileV108:
		bindings = bms.V108PublicationBindings()
	case ProfileCommon:
		i := instance{config: cfg}
		bindings = bms.CommonTable(i.commonScope()).Bindings
	case ProfileMonitor:
		for _, id := range []uint32{0x04010000, 0x04040000, 0x04050000} {
			bindings = append(bindings, bms.MonitorTable(id).Bindings...)
		}
	case ProfilePCS, ProfileLINK:
		return g.addProjectStorage(key, cfg)
	}
	g.addPack(packSubject(key), key, bindings)
	return nil
}

func (g portalReadGroups) addProjectStorage(key semdriver.InstanceKey, cfg InstanceConfig) error {
	id, err := cfg.receiverIdentity()
	if err != nil {
		return err
	}
	if cfg.Options.Profile == ProfilePCS {
		sel, err := NewPCSSelection(id, *cfg.Options.PCS)
		if err != nil {
			return err
		}
		g.addPack(projectPackID(string(key), "pack"), key, portalPCSBindings(sel, cfg.Context[0]))
		return nil
	}
	selections, err := NewLINKSelections(id, cfg.Options.Sources)
	if err != nil {
		return err
	}
	for n, entry := range selections.Entries {
		bindings := portalLINKBindings(entry, cfg.Context[n])
		g.addPack(projectPackID(string(key), linkPackLabel(hex2(entry.Source))), key, bindings)
	}
	return nil
}

func portalPCSBindings(sel canbusreg.Selection, ctx associationContext) []roweval.BindingRow {
	c := sel.SelectionSpecValue()
	in := pcsInput(sel, canbusreg.Evidence{}, ctx)
	switch c.Flavor {
	case "pcs-standard":
		q := pcs.Qualifiers(sel, in)
		if c.Direction == "bms-to-pcs" && ctx.PublisherResolved && q.Values["measured"] == "true" {
			return portalMatchedBindings(pcs.BoundTable().Bindings, q)
		}
	case "pcs-extended19":
		q := pcs.ExtendedQualifiers(sel, in.LINKInput, 0x1902)
		if c.Direction == "bms-to-pcs" && c.RouteSet && c.Destination == 0xf2 && c.Source != 0 && q.Values["extended-local-units"] == "true" {
			return portalMatchedBindings(pcs.BoundExtendedTable().Bindings, q)
		}
	}
	return nil
}

func portalLINKBindings(entry LINKEntry, ctx associationContext) []roweval.BindingRow {
	s := entry.Selection
	c := s.SelectionSpecValue()
	if entry.Coordinator || s.SelectionGroup() == "" || c.Direction != "module-to-coordinator" || c.Scope != "local" || c.Destination != 0xf4 || c.Source == 0xf4 {
		return nil
	}
	in := linkContext(c, canbusreg.Evidence{})
	q := link.FineQualifiers(s, in, ctx.summaryGates())
	return append(portalMatchedBindings(link.BoundTable().Bindings, q), portalMatchedBindings(link.BoundFineTable().Bindings, q)...)
}

func portalMatchedBindings(bindings []roweval.BindingRow, q roweval.Qualifiers) []roweval.BindingRow {
	return slices.DeleteFunc(bindings, func(b roweval.BindingRow) bool {
		for key, want := range b.When.Equal {
			if got, ok := q.Values[key]; !ok || got != want {
				return true
			}
		}
		return false
	})
}
