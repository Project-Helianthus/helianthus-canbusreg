package driver

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/bms"
)

// The storage mapping gate states one relation, from a storage system to a
// battery, on the operator's statement alone. Both ends exist only where the
// operator names them in the options of an instance, and their home is the asset
// of that instance: an equal label in another instance names another resource.
// No pack is an end of the relation, and no anchor has an owner as its parent.
const (
	ownerLabelBytes                               = 128
	ownerEvidenceContract  semreg.ContractVersion = "helianthus.configuration/v1"
	ownerEvidenceKind      semreg.DefinitionID    = "evidence.configuration"
	ownerEvidenceSeparator                        = "\x00"
)

// validateStorageOwners checks the operator's labels. An empty label names no
// owner. The options decoder refuses a repeated member before this check.
func validateStorageOwners(o Options) error {
	for _, member := range []struct{ name, label string }{{"system", o.System}, {"battery", o.Battery}} {
		switch {
		case member.label == "":
		case o.Profile == ProfileGree:
			return fmt.Errorf("options: %s does not apply to profile %q", member.name, ProfileGree)
		case len(member.label) > ownerLabelBytes || !identityPart.MatchString(member.label):
			return fmt.Errorf("options: %s %q is not a valid label", member.name, member.label)
		}
	}
	return nil
}

// storageOwners is the part of a batch that states the declared storage system
// and battery.
type storageOwners struct {
	resources   []semreg.Resource
	relations   []semreg.RelationInstance
	withdrawals []semreg.RelationKey
}

func (o storageOwners) empty() bool {
	return len(o.resources)+len(o.relations)+len(o.withdrawals) == 0
}

func ownerPrefix(key semdriver.InstanceKey, kind IdentityKind) string {
	return "can/" + string(key) + "/" + string(kind) + "/"
}

// declaredOwners is the graph that the options of one instance state: each named
// owner, and the relation of every stated row whose two ends are both named.
func declaredOwners(key semdriver.InstanceKey, o Options) storageOwners {
	var out storageOwners
	named := map[semreg.DefinitionID]semreg.ResourceID{}
	for _, owner := range []struct {
		kind   semreg.DefinitionID
		class  semreg.AnchorClass
		prefix string
		label  string
	}{
		{"resource.battery", semreg.AnchorEquipment, ownerPrefix(key, IdentityStorageBattery), o.Battery},
		{"resource.storage_system", semreg.AnchorFunction, ownerPrefix(key, IdentityStorageSystem), o.System},
	} {
		if owner.label == "" {
			continue
		}
		id := semreg.ResourceID(owner.prefix + owner.label)
		origin := ownerOrigin(key, string(owner.kind), string(id))
		named[owner.kind] = id
		out.resources = append(out.resources, semreg.Resource{
			ResourceID: id, Kind: owner.kind,
			Anchor: semreg.ResourceAnchor{
				Class: owner.class, Basis: semreg.AnchorOperatorSlot,
				Slot: textPtr(owner.label), Evidence: origin.Evidence,
			},
			State: semreg.ResourceCurrent, Origin: origin, Revision: "1",
		})
	}
	for _, row := range bms.RelationRows() {
		from, to := named[row.From], named[row.To]
		if !row.Stated || from == "" || to == "" {
			continue
		}
		origin := ownerOrigin(key, string(row.Definition.ID), string(from), string(to))
		out.relations = append(out.relations, semreg.RelationInstance{
			Definition: semreg.PackElement(row.Definition), From: from, To: to,
			State: semreg.LinkQualified, BasisClass: row.Basis, Basis: origin.Evidence,
			Origin: origin, Revision: "1",
		})
	}
	return out
}

// ownerOrigin is the operator's statement of one record. Its evidence is the
// digest of what the statement names, so it is the same on every start.
func ownerOrigin(key semdriver.InstanceKey, statement ...string) semreg.OriginRef {
	sum := sha256.Sum256([]byte(strings.Join(statement, ownerEvidenceSeparator)))
	return semreg.OriginRef{
		OriginID: semreg.OriginID("origin.operator." + string(key)), Kind: semreg.OriginOperator,
		Evidence: []semreg.EvidenceRef{{
			Owner: "driver.canbusreg", Kind: ownerEvidenceKind, Digest: semreg.Digest(fmt.Sprintf("sha256:%x", sum)),
			Contract: ownerEvidenceContract, Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
		}},
	}
}

// dueOwners is what this session still has to publish of the declaration. The
// host keeps an operator's record across sessions until it is withdrawn, so a
// record it holds is left alone and one the options no longer state is
// withdrawn. A capture that fails leaves the declaration for the next batch.
func (i *instance) dueOwners(ctx context.Context, session semdriver.Session) storageOwners {
	if i.ownersPublished || i.config.Options.Profile == ProfileGree {
		return storageOwners{}
	}
	held, ok := i.heldOwners(ctx, session)
	if !ok {
		return storageOwners{}
	}
	declared := declaredOwners(i.key, i.config.Options)
	var due storageOwners
	stated := map[semreg.ResourceID]bool{}
	for _, resource := range declared.resources {
		stated[resource.ResourceID] = true
		at := slices.IndexFunc(held.resources, func(old semreg.Resource) bool { return old.ResourceID == resource.ResourceID })
		if at >= 0 {
			if held.resources[at].State == semreg.ResourceCurrent {
				continue
			}
			resource.Revision = nextGreeRevision(held.resources[at].Revision)
		}
		due.resources = append(due.resources, resource)
	}
	for _, old := range held.resources {
		if !stated[old.ResourceID] && old.State == semreg.ResourceCurrent {
			old.State, old.Revision = semreg.ResourceWithdrawn, nextGreeRevision(old.Revision)
			due.resources = append(due.resources, old)
		}
	}
	has := func(relations []semreg.RelationInstance, one semreg.RelationInstance) bool {
		return slices.ContainsFunc(relations, func(other semreg.RelationInstance) bool { return relationKey(other) == relationKey(one) })
	}
	for _, relation := range declared.relations {
		if !has(held.relations, relation) {
			due.relations = append(due.relations, relation)
		}
	}
	for _, old := range held.relations {
		if !has(declared.relations, old) {
			due.withdrawals = append(due.withdrawals, relationKey(old))
		}
	}
	i.ownersPublished = due.empty()
	return due
}

func relationKey(relation semreg.RelationInstance) semreg.RelationKey {
	return semreg.RelationKey{Definition: relation.Definition, From: relation.From, To: relation.To}
}

// heldOwners is the storage systems and batteries of this instance that the host
// holds, and the relations that start at one of its systems.
func (i *instance) heldOwners(ctx context.Context, session semdriver.Session) (storageOwners, bool) {
	var held storageOwners
	input := session.SemanticInput()
	if input == nil {
		return held, true
	}
	cut, err := input.Capture(ctx, semdriver.Filter{})
	if err != nil {
		return held, false
	}
	system, battery := ownerPrefix(i.key, IdentityStorageSystem), ownerPrefix(i.key, IdentityStorageBattery)
	for _, snapshot := range cut.Snapshots {
		for _, resource := range snapshot.Resources {
			if id := string(resource.ResourceID); strings.HasPrefix(id, system) || strings.HasPrefix(id, battery) {
				held.resources = append(held.resources, resource)
			}
		}
		for _, relation := range snapshot.Relations {
			if strings.HasPrefix(string(relation.From), system) {
				held.relations = append(held.relations, relation)
			}
		}
	}
	return held, true
}

// commitOwners commits the batch together with what is due of the declaration.
// It is false when nothing is due or the host refuses the batch: the caller then
// commits the batch alone, so the observations of the frame are not lost with
// the declaration, which stays due.
func (i *instance) commitOwners(ctx context.Context, session semdriver.Session, batch semreg.PublicationBatch, samples []semdriver.Sample) bool {
	due := i.dueOwners(ctx, session)
	if due.empty() {
		return false
	}
	batch.ResourceUpserts = append(slices.Clone(batch.ResourceUpserts), due.resources...)
	slices.SortFunc(batch.ResourceUpserts, func(a, b semreg.Resource) int { return cmp.Compare(a.ResourceID, b.ResourceID) })
	batch.RelationUpserts, batch.RelationWithdrawals = due.relations, due.withdrawals
	digest, err := batch.ComputedDigest()
	if err != nil {
		return false
	}
	batch.BatchDigest = digest
	i.ownersPublished = commitPublication(ctx, session, batch, samples)
	return i.ownersPublished
}
