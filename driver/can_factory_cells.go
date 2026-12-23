package driver

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/Project-Helianthus/helianthus-canbus"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/bms"
)

// A voltage extremum is a fact of the cell that the frame's index names. The
// cell resource stands below the pack of the frame, or below the module of that
// pack where the profile names one. Its identifier is its parent's identifier
// and its anchor slot, so it never depends on the order of arrival.
const (
	cellDimensionID semreg.DefinitionID = "storage.dimension.cell"
	factCellMaximum semreg.DefinitionID = "storage.cell.voltage_maximum"
	factCellMinimum semreg.DefinitionID = "storage.cell.voltage_minimum"

	kindBatteryModule semreg.DefinitionID = "resource.battery_module"
	kindBatteryCell   semreg.DefinitionID = "resource.battery_cell"

	moduleSlotPrefix = "module-"
	cellSlotPrefix   = "cell-"

	// v104CellCount is the number of cells the V1.04 index can name: 1 to 16.
	v104CellCount = 16
)

// cellOf is the resource identifier of the cell that the frame names for the
// extremum. It is false where the profile states no index, or where the index
// does not name a cell of the pack: the value then stays a native member.
func (i *instance) cellOf(frame canbus.Frame, fact semreg.DefinitionID) (string, bool) {
	if (fact != factCellMaximum && fact != factCellMinimum) || frame.DLC() != 8 || frame.RawDLC() != 8 {
		return "", false
	}
	p := frame.Bytes()
	maximum := fact == factCellMaximum
	// The 0x319 and 0x327 layouts give the highest cell in B5 and the lowest
	// in B6.
	at := 6
	if maximum {
		at = 5
	}
	identifier, extended := frame.ID().Value(), frame.ID().Extended()
	key := string(i.key)
	switch i.config.Options.Profile {
	case ProfileV104:
		index := int(p[at])
		if extended || identifier != 0x319 || index < 1 || index > v104CellCount {
			return "", false
		}
		return cellIdentifier(packSubject(i.key), index), true
	case ProfileV108:
		if extended || identifier != 0x319 {
			return "", false
		}
		return cellIdentifier(packSubject(i.key), int(p[at])), true
	case ProfilePCS:
		if i.config.Options.PCS == nil {
			return "", false
		}
		// An index of an aggregate view is local to one of its stacks and
		// names no cell of the pack.
		local := i.config.Options.PCS.Scope == "local"
		pack := projectPackID(key, "pack")
		switch {
		case !extended && identifier == 0x319 && local:
			return cellIdentifier(pack, int(p[at])), true
		case !extended && identifier == 0x327:
			return cellIdentifier(moduleIdentifier(pack, strconv.Itoa(int(p[0]))), int(p[at])), true
		case extended && identifier>>16 == 0x1905 && local:
			word := 4
			if maximum {
				word = 0
			}
			return cellIdentifier(pack, int(p[word])|int(p[word+1])<<8), true
		}
	case ProfileLINK:
		// The frame gives a cell number for the lowest voltage only.
		if !extended || identifier>>16 != 0x1806 || maximum {
			return "", false
		}
		source := linkModuleLabel(uint8(identifier))
		pack := projectPackID(key, "pack."+source)
		return cellIdentifier(moduleIdentifier(pack, source), int(p[3])), true
	}
	return "", false
}

func linkModuleLabel(source uint8) string {
	const digits = "0123456789ABCDEF"
	return string([]byte{digits[source>>4], digits[source&0x0f]})
}

func moduleIdentifier(pack, module string) string {
	return pack + "/" + moduleSlotPrefix + module
}

func cellIdentifier(parent string, index int) string {
	return parent + "/" + cellSlotPrefix + strconv.Itoa(index)
}

// splitResource splits a resource identifier below a parent into the parent and
// the slot, when the last segment has the prefix.
func splitResource(id, prefix string) (parent, slot string, ok bool) {
	at := strings.LastIndex(id, "/"+prefix)
	if at < 0 || strings.Contains(id[at+1:], "/") {
		return "", "", false
	}
	return id[:at], id[at+1:], true
}

func cellDimensionText(fact semreg.FactCandidate) string {
	for _, dim := range fact.Key.Dimensions {
		if dim.ID == cellDimensionID && dim.Value.Text != nil {
			return *dim.Value.Text
		}
	}
	return ""
}

// subjectPack is the pack of a candidate: its pack dimension, or the pack above
// its cell.
func subjectPack(fact semreg.FactCandidate) string {
	if pack := packDimensionText(fact); pack != "" {
		return pack
	}
	parent, _, ok := splitResource(cellDimensionText(fact), cellSlotPrefix)
	if !ok {
		return ""
	}
	if pack, _, module := splitResource(parent, moduleSlotPrefix); module {
		return pack
	}
	return parent
}

// placeCells keys each cell candidate of the frame to the cell the frame names.
// The row bindings key a cell fact by the subject role, which is not a
// resource. A candidate whose frame names no cell is dropped and returned: the
// value an earlier frame put on a cell no longer holds. A candidate keeps its
// identity from cell to cell, so a new value leaves the previous cell.
func (i *instance) placeCells(evidence canbusreg.Evidence, evals map[string]roweval.Evaluation) []semreg.CandidateID {
	var unplaced []semreg.CandidateID
	for id, ev := range evals {
		if ev.Candidate == nil || cellDimensionText(*ev.Candidate) == "" {
			continue
		}
		candidate := *ev.Candidate
		cell, ok := i.cellOf(evidence.Frame, candidate.Key.FactID)
		if !ok {
			unplaced = append(unplaced, candidate.CandidateID)
			ev.Candidate, ev.Subject = nil, nil
			evals[id] = ev
			continue
		}
		candidate.Key.Dimensions = slices.Clone(candidate.Key.Dimensions)
		for n := range candidate.Key.Dimensions {
			if candidate.Key.Dimensions[n].ID == cellDimensionID {
				text := cell
				candidate.Key.Dimensions[n].Value.Text = &text
			}
		}
		ev.Candidate = &candidate
		evals[id] = ev
	}
	slices.Sort(unplaced)
	return unplaced
}

// declareComponents keeps the module and cell records this session still has to
// send, so it sends each once. The host keeps a resource across sessions, and
// the record of a native slot carries the source path of the observation that
// declared it. A record the host holds on a current binding, or from the
// configuration, is left alone. One whose binding has ended is sent at the held
// revision plus one, which puts its origin on this session's binding and releases
// the ended source epoch.
func (i *instance) declareComponents(ctx context.Context, session semdriver.Session, resources []semreg.Resource) []semreg.Resource {
	component := func(resource semreg.Resource) bool { return resource.Anchor.Class == semreg.AnchorComponent }
	resources = slices.DeleteFunc(resources, func(resource semreg.Resource) bool {
		return component(resource) && i.declared[resource.ResourceID]
	})
	input := session.SemanticInput()
	if input == nil || !slices.ContainsFunc(resources, component) {
		return resources
	}
	cut, err := input.Capture(ctx, semdriver.Filter{})
	if err != nil {
		return resources
	}
	held := map[semreg.ResourceID]semreg.Resource{}
	current := map[semreg.NativeBindingID]bool{}
	for _, snapshot := range cut.Snapshots {
		for _, resource := range snapshot.Resources {
			held[resource.ResourceID] = resource
		}
		for _, binding := range snapshot.Bindings {
			current[binding.BindingID] = binding.State == semreg.BindingCurrent
		}
	}
	out := resources[:0]
	for _, resource := range resources {
		old, ok := held[resource.ResourceID]
		if !component(resource) || !ok {
			out = append(out, resource)
			continue
		}
		if old.State == semreg.ResourceCurrent && (old.Origin.BindingID == nil || current[*old.Origin.BindingID]) {
			i.declare(old)
			continue
		}
		resource.Revision = nextGreeRevision(old.Revision)
		out = append(out, resource)
	}
	return out
}

// declare records a module or cell the host took from this session.
func (i *instance) declare(resource semreg.Resource) {
	if resource.Anchor.Class != semreg.AnchorComponent {
		return
	}
	if i.declared == nil {
		i.declared = map[semreg.ResourceID]bool{}
	}
	i.declared[resource.ResourceID] = true
}

// cellRoles resolves every subject role of the cell bindings.
func cellRoles(instance semdriver.InstanceKey, source string, bindings []roweval.BindingRow) roweval.Roles {
	suffix := "cell"
	if source != "" {
		suffix += "." + source
	}
	capability := semreg.CapabilityInstanceID("capability." + string(instance) + "." + suffix)
	subjects := map[string]roweval.RoleBinding{}
	for _, binding := range bindings {
		subjects[binding.SubjectRole] = roweval.RoleBinding{ServiceInstance: semreg.ServiceInstanceID("service." + string(instance) + "." + suffix), CapabilityInstance: &capability}
	}
	return roweval.Roles{Subjects: subjects, Catalog: roleCatalog(bindings)}
}

// withCellRole adds the cell role of the V1.04 and V1.08 cell bindings to the
// pack acquisition. The coordinate only resolves the role: placeCells replaces
// it with the cell of the frame.
func (i *instance) withCellRole(acquired roweval.Acquired[bms.Selector], bindings []roweval.BindingRow) roweval.Acquired[bms.Selector] {
	cells := bms.CellBindings()
	acquired.Roles.Subjects[bms.CellRole] = cellRoles(i.key, "", cells).Subjects[bms.CellRole]
	acquired.Roles.Catalog = roleCatalog(append(slices.Clone(bindings), cells...))
	acquired.Coordinates[bms.CellCoordinate] = packSubject(i.key)
	return acquired
}

// attachCellCandidates adds the candidates of the cell bindings of the table to
// the rows the frame's evaluation returned.
func attachCellCandidates[S comparable](i *instance, table roweval.Table[S], e canbusreg.Evidence, q roweval.Qualifiers, desc roweval.Descriptors[S], rows map[string]roweval.Evaluation) (map[string]roweval.Evaluation, error) {
	table.Bindings = slices.DeleteFunc(slices.Clone(table.Bindings), func(b roweval.BindingRow) bool {
		return b.Read == nil || (b.Read.Fact.ID != factCellMaximum && b.Read.Fact.ID != factCellMinimum)
	})
	admitted := map[S]struct{}{}
	for _, row := range table.Native {
		if _, ok := rows[row.ID]; ok {
			admitted[row.At] = struct{}{}
		}
	}
	extra, err := candidatesOf(table, e, q, desc, i.projectTemplate(e, policyOf(table.Bindings), ""), cellRoles(i.key, "", table.Bindings), func(at S) bool {
		_, ok := admitted[at]
		return ok
	})
	if err != nil {
		return nil, err
	}
	return mergeCandidates(rows, extra), nil
}

// cellResources declares the cells the candidates name, and the modules above
// them. A module is a configured position, the LINK source address or the PCS
// slot the instance admits, so it is an operator slot; a cell is the slot its
// frame states.
func cellResources(key string, facts []semreg.FactCandidate) []semreg.Resource {
	seen := map[string]semreg.Resource{}
	for _, fact := range facts {
		cell := cellDimensionText(fact)
		parent, slot, ok := splitResource(cell, cellSlotPrefix)
		if !ok {
			continue
		}
		if pack, moduleSlot, module := splitResource(parent, moduleSlotPrefix); module {
			seen[parent] = componentResource(key, parent, kindBatteryModule, pack, moduleSlot, semreg.AnchorOperatorSlot, fact.Origin)
		}
		seen[cell] = componentResource(key, cell, kindBatteryCell, parent, slot, semreg.AnchorNativeSlot, fact.Origin)
	}
	out := make([]semreg.Resource, 0, len(seen))
	for _, resource := range seen {
		out = append(out, resource)
	}
	slices.SortFunc(out, func(a, b semreg.Resource) int { return strings.Compare(string(a.ResourceID), string(b.ResourceID)) })
	return out
}

// componentResource is the record of a module or cell. A native slot takes the
// source path of the candidate that names it.
func componentResource(key, id string, kind semreg.DefinitionID, parent, slot string, basis semreg.AnchorBasis, observed semreg.OriginRef) semreg.Resource {
	above := semreg.ResourceID(parent)
	evidence := frameEvidence([]byte("resource." + id))
	origin := semreg.OriginRef{
		OriginID: semreg.OriginID("origin." + key + ".component"), Kind: semreg.OriginNativeObservation,
		SourceID: observed.SourceID, SourceEpochID: observed.SourceEpochID, BindingID: observed.BindingID,
		Evidence: []semreg.EvidenceRef{evidence},
	}
	if basis == semreg.AnchorOperatorSlot {
		origin = semreg.OriginRef{
			OriginID: semreg.OriginID("origin.operator." + key), Kind: semreg.OriginOperator,
			Evidence: []semreg.EvidenceRef{evidence},
		}
	}
	return semreg.Resource{
		ResourceID: semreg.ResourceID(id), Kind: kind,
		Anchor: semreg.ResourceAnchor{
			Class: semreg.AnchorComponent, Basis: basis,
			Parent: &above, Slot: &slot, Evidence: []semreg.EvidenceRef{evidence},
		},
		State: semreg.ResourceCurrent, Origin: origin, Revision: "1",
	}
}
