package bms

import (
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// storagePack is the pinned storage pack that owns the relation definitions
// below. Its catalog entries are the element catalog of helianthus-semreg,
// read by the tests.
var storagePack = semreg.PackRef{ID: "helianthus.pack.storage", Version: "1.1.0"}

// ResourceRow defines one resource kind of the BMS family. The anchor class is
// the catalog attribute of the kind.
type ResourceRow struct {
	Kind   semreg.DefinitionID
	Anchor semreg.AnchorClass
}

// RelationRow is one storage relation definition of the BMS family. CoreType,
// From, To, Cardinality, OverTime and Basis are the catalog attributes of the
// definition; From and To are the resource kinds at its ends. Stated reports
// that the storage mapping gate of the CAN profiles states the relation. An
// instance of any other definition stays unknown and is not published.
type RelationRow struct {
	Definition  semreg.DefinitionRef
	CoreType    string
	From        semreg.DefinitionID
	To          semreg.DefinitionID
	Cardinality string
	OverTime    bool
	Basis       semreg.RelationBasis
	Stated      bool
}

// ResourceRows returns the resource kinds of the BMS family: the battery,
// its modules and its cells. A battery exists only where the operator declares
// it, and a module or a cell only where a frame names a cell. The function
// returns a fresh slice on every call.
func ResourceRows() []ResourceRow {
	return []ResourceRow{
		{Kind: "resource.battery", Anchor: semreg.AnchorEquipment},
		{Kind: "resource.battery_module", Anchor: semreg.AnchorComponent},
		{Kind: "resource.battery_cell", Anchor: semreg.AnchorComponent},
	}
}

// RelationRows returns the three storage relations that connect the storage
// system, the battery, the pack and the pack interface. Only system_battery is
// stated: the operator declares both of its ends. No CAN profile says which
// packs form one battery, so battery_pack has no native ground for its gate_rule
// basis, and no storage interface is published. The function returns a fresh
// slice on every call.
func RelationRows() []RelationRow {
	return []RelationRow{
		{
			Definition:  storageRelation("storage.relation.system_battery"),
			CoreType:    "groups",
			From:        "resource.storage_system",
			To:          "resource.battery",
			Cardinality: "one_to_many",
			OverTime:    false,
			Basis:       semreg.RelationConfiguration,
			Stated:      true,
		},
		{
			Definition:  storageRelation("storage.relation.battery_pack"),
			CoreType:    "contains",
			From:        "resource.battery",
			To:          "resource.battery_pack",
			Cardinality: "one_to_many",
			OverTime:    false,
			Basis:       semreg.RelationGateRule,
		},
		{
			Definition:  storageRelation("storage.relation.pack_interface"),
			CoreType:    "contains",
			From:        "resource.battery_pack",
			To:          "resource.storage_interface",
			Cardinality: "one_to_many",
			OverTime:    false,
			Basis:       semreg.RelationGateRule,
		},
	}
}

// storageRelation names one relation definition of the pinned storage pack at
// its catalog version.
func storageRelation(id semreg.DefinitionID) semreg.DefinitionRef {
	return semreg.DefinitionRef{Pack: storagePack, ID: id, Version: storagePack.Version}
}
