package driver

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/bms"
)

// The storage mapping gate states one relation, from a storage system to a
// battery, on the operator's statement alone. Both ends exist only where the
// operator names them in the options of an instance. A kind and label identify
// one resource in the home asset, shared by every declaration of that tuple.
// No pack is an end of the relation, and no anchor has an owner as its parent.
const (
	ownerLabelBytes                               = 128
	ownerEvidenceContract  semreg.ContractVersion = "helianthus.configuration/v1"
	ownerEvidenceKind      semreg.DefinitionID    = "evidence.configuration"
	ownerEvidenceSeparator                        = "\x00"

	// ownerLabelMark starts the last segment of an owner's identifier. The last
	// segment of every other identifier starts with a letter or a digit, so an
	// owner never has the identifier of a pack of another instance.
	ownerLabelMark = "@"

	// A refused withdrawal is sent again after these delays, which are those of
	// a refused start.
	withdrawalRetryDelay    = time.Second
	withdrawalRetryMaxDelay = 30 * time.Second

	kindStorageSystem semreg.DefinitionID = "resource.storage_system"
	kindBattery       semreg.DefinitionID = "resource.battery"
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
// and battery. The absences are only read: the driver states none.
type storageOwners struct {
	resources          []semreg.Resource
	relations          []semreg.RelationInstance
	absences           []semreg.RelationAbsence
	withdrawals        []semreg.RelationKey
	absenceWithdrawals []semreg.RelationAbsenceKey
	// waiting is set while an owner that the options no longer state stays,
	// because a native record names it.
	waiting bool
}

func (o storageOwners) empty() bool {
	return len(o.resources)+len(o.relations)+len(o.withdrawals)+len(o.absenceWithdrawals) == 0
}

func ownerPrefix(asset semreg.AssetID, kind IdentityKind) string {
	// The digest keeps the resource identifier within SemReg's wire limit even
	// for a maximum-length asset ID and label.
	return fmt.Sprintf("can/asset/%x/%s/%s", sha256.Sum256([]byte(asset)), kind, ownerLabelMark)
}

// declaredOwners is the graph that the options of one instance state: each named
// owner, and the relation of every stated row whose two ends are both named.
func declaredOwners(asset semreg.AssetID, key semdriver.InstanceKey, o Options) storageOwners {
	var out storageOwners
	named := map[semreg.DefinitionID]semreg.ResourceID{}
	for _, owner := range []struct {
		kind   semreg.DefinitionID
		class  semreg.AnchorClass
		prefix string
		label  string
	}{
		{kindBattery, semreg.AnchorEquipment, ownerPrefix(asset, IdentityStorageBattery), o.Battery},
		{kindStorageSystem, semreg.AnchorFunction, ownerPrefix(asset, IdentityStorageSystem), o.System},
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
				// Parentless slots must distinguish assets in a multi-asset cut.
				Slot: textPtr(fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(id)))), Evidence: origin.Evidence,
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
	return semreg.OriginRef{
		OriginID: "origin.operator.canbusreg", Kind: semreg.OriginOperator,
		Evidence: []semreg.EvidenceRef{ownerEvidence(key, statement...)},
	}
}

// A configuration origin has no session source. Each instance contributes its
// own evidence to the shared SemReg record, across receive generations.
func ownerEvidence(key semdriver.InstanceKey, statement ...string) semreg.EvidenceRef {
	sum := sha256.Sum256([]byte(string(key) + ownerEvidenceSeparator + strings.Join(statement, ownerEvidenceSeparator)))
	return semreg.EvidenceRef{
		Owner: "driver.canbusreg", Kind: ownerEvidenceKind, Digest: semreg.Digest(fmt.Sprintf("sha256:%x", sum)),
		Contract: ownerEvidenceContract, Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
	}
}

func addOwnerEvidence(held []semreg.EvidenceRef, claim semreg.EvidenceRef) []semreg.EvidenceRef {
	// SemReg orders evidence by owner, kind, contract and digest.
	key := func(e semreg.EvidenceRef) string {
		return strings.Join([]string{string(e.Owner), string(e.Kind), string(e.Contract), string(e.Digest)}, ownerEvidenceSeparator)
	}
	at, found := slices.BinarySearchFunc(held, claim, func(a, b semreg.EvidenceRef) int { return cmp.Compare(key(a), key(b)) })
	if found {
		return nil
	}
	return slices.Insert(slices.Clone(held), at, claim)
}

func removeOwnerEvidence(held []semreg.EvidenceRef, claim semreg.EvidenceRef) ([]semreg.EvidenceRef, bool) {
	at := slices.Index(held, claim)
	if at < 0 {
		return nil, false
	}
	return slices.Delete(slices.Clone(held), at, at+1), true
}

// dueOwners is what this session still has to publish of the declaration. The
// host keeps an operator's record across sessions until it is withdrawn, so a
// record it holds is left alone and one the options no longer state is
// withdrawn. A capture that fails leaves the declaration for the next batch.
func (i *instance) dueOwners(ctx context.Context, session semdriver.Session) storageOwners {
	asset, held, ok := heldOwners(ctx, session)
	if !ok {
		return storageOwners{}
	}
	declared := declaredOwners(asset, i.key, i.config.Options)
	due := unstatedOwners(i.key, held, declared)
	for _, resource := range declared.resources {
		at := slices.IndexFunc(held.resources, func(old semreg.Resource) bool { return old.ResourceID == resource.ResourceID })
		if at >= 0 {
			old := held.resources[at]
			if old.State == semreg.ResourceCurrent {
				evidence := addOwnerEvidence(old.Origin.Evidence, resource.Origin.Evidence[0])
				if evidence == nil {
					continue
				}
				resource = old
				resource.Origin.Evidence, resource.Anchor.Evidence = evidence, evidence
			}
			resource.Revision = nextGreeRevision(old.Revision)
		}
		due.resources = append(due.resources, resource)
	}
	for _, relation := range declared.relations {
		at := slices.IndexFunc(held.relations, func(old semreg.RelationInstance) bool { return relationKey(old) == relationKey(relation) })
		if at >= 0 {
			old := held.relations[at]
			if old.BasisClass != semreg.RelationConfiguration {
				continue
			}
			evidence := addOwnerEvidence(old.Origin.Evidence, relation.Origin.Evidence[0])
			if evidence == nil {
				continue
			}
			relation = old
			relation.Origin.Evidence, relation.Basis = evidence, evidence
			relation.State, relation.Revision = semreg.LinkQualified, nextGreeRevision(old.Revision)
		}
		due.relations = append(due.relations, relation)
	}
	slices.SortFunc(due.relations, compareStorageRelations)
	i.ownersPublished = due.empty()
	return due
}

// unstatedOwners removes this instance's claims. Withdrawing the last claim to
// a resource also removes its dependent configuration records. SemReg leaves a
// native record with its source, so a resource it names waits for that source.
func unstatedOwners(key semdriver.InstanceKey, held, declared storageOwners) storageOwners {
	var due storageOwners
	withdrawn := map[semreg.ResourceID]bool{}
	for _, old := range held.resources {
		stated := slices.ContainsFunc(declared.resources, func(one semreg.Resource) bool { return one.ResourceID == old.ResourceID })
		claim := ownerEvidence(key, string(old.Kind), string(old.ResourceID))
		evidence, own := removeOwnerEvidence(old.Origin.Evidence, claim)
		switch {
		case stated || !own || old.State != semreg.ResourceCurrent:
			continue
		case len(evidence) != 0:
			old.Origin.Evidence, old.Anchor.Evidence = evidence, evidence
		case held.nativelyNamed(old.ResourceID):
			due.waiting = true
			continue
		default:
			old.State, withdrawn[old.ResourceID] = semreg.ResourceWithdrawn, true
		}
		old.Revision = nextGreeRevision(old.Revision)
		due.resources = append(due.resources, old)
	}
	for _, old := range held.relations {
		if withdrawn[old.From] || withdrawn[old.To] {
			due.withdrawals = append(due.withdrawals, relationKey(old))
			continue
		}
		if slices.ContainsFunc(declared.relations, func(one semreg.RelationInstance) bool { return relationKey(one) == relationKey(old) }) {
			continue
		}
		claim := ownerEvidence(key, string(old.Definition.ID), string(old.From), string(old.To))
		evidence, own := removeOwnerEvidence(old.Origin.Evidence, claim)
		if !own || old.BasisClass != semreg.RelationConfiguration {
			continue
		}
		if len(evidence) == 0 {
			due.withdrawals = append(due.withdrawals, relationKey(old))
		} else {
			old.Origin.Evidence, old.Basis = evidence, evidence
			old.State, old.Revision = semreg.LinkQualified, nextGreeRevision(old.Revision)
			due.relations = append(due.relations, old)
		}
	}
	for _, old := range held.absences {
		if withdrawn[old.Resource] {
			due.absenceWithdrawals = append(due.absenceWithdrawals,
				semreg.RelationAbsenceKey{Definition: old.Definition, Resource: old.Resource, Side: old.Side})
		}
	}
	return due
}

// nativelyNamed reports whether a relation or an absence statement with a native
// basis names the resource.
func (o storageOwners) nativelyNamed(id semreg.ResourceID) bool {
	return slices.ContainsFunc(o.relations, func(one semreg.RelationInstance) bool {
		return one.BasisClass != semreg.RelationConfiguration && (one.From == id || one.To == id)
	}) || slices.ContainsFunc(o.absences, func(one semreg.RelationAbsence) bool {
		return one.BasisClass != semreg.RelationConfiguration && one.Resource == id
	})
}

// startOwnerWithdrawal withdraws, before the first record is received, what the
// options no longer state. A withdrawal that the host refuses, or that waits for
// a native record of another source to end, is sent again beside the receive loop, because a silent interface has no record to send it
// with and a Gree record does not state owners. The result ends the attempts and
// waits for the last one.
func (i *instance) startOwnerWithdrawal(ctx context.Context, session semdriver.Session) (stop func()) {
	if i.withdrawUnstatedOwners(ctx, session) {
		return func() {}
	}
	wait := i.clock.Wait
	if wait == nil {
		wait = waitCadence
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		delay := withdrawalRetryDelay
		for wait(ctx, delay) == nil && !i.withdrawUnstatedOwners(ctx, session) {
			delay = min(2*delay, withdrawalRetryMaxDelay)
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// withdrawUnstatedOwners withdraws what the options no longer state. It is true
// when nothing is left to withdraw. The host keeps an operator's record across
// sessions, and the profile can have changed too, so this applies to every
// profile.
func (i *instance) withdrawUnstatedOwners(ctx context.Context, session semdriver.Session) bool {
	i.publishing.Lock()
	defer i.publishing.Unlock()
	if session == nil || session.Publisher() == nil || session.SemanticInput() == nil || i.withdrawn() {
		return true
	}
	unlock := i.lockStoragePublication()
	defer unlock()
	asset, held, ok := heldOwners(ctx, session)
	if !ok {
		return false
	}
	due := unstatedOwners(i.key, held, declaredOwners(asset, i.key, i.config.Options))
	return (due.empty() || i.commitOwnersAlone(ctx, session, due)) && !due.waiting
}

// publishOwners publishes what is due of the declaration without an observation,
// for a record whose values are all native members.
func (i *instance) publishOwners(ctx context.Context, session semdriver.Session) {
	if i.ownersPublished || i.config.Options.Profile == ProfileGree {
		return
	}
	unlock := i.lockStoragePublication()
	defer unlock()
	if due := i.dueOwners(ctx, session); !due.empty() {
		i.ownersPublished = i.commitOwnersAlone(ctx, session, due)
	}
}

// commitOwnersAlone commits the owners in a batch of their own.
func (i *instance) commitOwnersAlone(ctx context.Context, session semdriver.Session, due storageOwners) bool {
	slices.SortFunc(due.relations, compareStorageRelations)
	batch, err := session.Prepare(func(b *semreg.PublicationBatch) {
		if !i.sourcePublished {
			b.SourceUpserts = []semreg.SourceDescriptor{
				publicationSource(string(i.key), i.config.Options.Profile, b.SourceID, b.SourceEpochID, b.ObservedAt),
			}
		}
		b.ResourceUpserts, b.RelationUpserts = inResourceOrder(due.resources), due.relations
		b.RelationWithdrawals, b.AbsenceWithdrawals = due.withdrawals, due.absenceWithdrawals
	})
	if err != nil || !commitPublication(ctx, session, batch, nil) {
		return false
	}
	i.sourcePublished = true
	return true
}

// inResourceOrder is one list of the resources in the order of their
// identifiers. The host refuses a batch with another order.
func inResourceOrder(resources []semreg.Resource, more ...semreg.Resource) []semreg.Resource {
	all := slices.Concat(resources, more)
	slices.SortFunc(all, func(a, b semreg.Resource) int { return cmp.Compare(a.ResourceID, b.ResourceID) })
	return all
}

func compareStorageRelations(a, b semreg.RelationInstance) int {
	// All staged storage declarations have the same definition.
	return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To))
}

func relationKey(relation semreg.RelationInstance) semreg.RelationKey {
	return semreg.RelationKey{Definition: relation.Definition, From: relation.From, To: relation.To}
}

// heldOwners reads the configured resources and the records that name them in
// the home asset stamped by SemReg.
func heldOwners(ctx context.Context, session semdriver.Session) (semreg.AssetID, storageOwners, bool) {
	var held storageOwners
	input := session.SemanticInput()
	if input == nil {
		return "", held, false
	}
	stamp, err := session.Prepare(nil)
	if err != nil {
		return "", held, false
	}
	asset := stamp.AssetID
	cut, err := input.Capture(ctx, semdriver.Filter{Assets: []semreg.AssetID{asset}})
	if err != nil {
		return "", held, false
	}
	battery, system := ownerPrefix(asset, IdentityStorageBattery), ownerPrefix(asset, IdentityStorageSystem)
	owner := func(resource semreg.Resource) bool {
		id := string(resource.ResourceID)
		return resource.Kind == kindStorageSystem && strings.HasPrefix(id, system) ||
			resource.Kind == kindBattery && strings.HasPrefix(id, battery)
	}
	for _, snapshot := range cut.Snapshots {
		if snapshot.AssetID != asset {
			continue
		}
		for _, resource := range snapshot.Resources {
			if owner(resource) {
				held.resources = append(held.resources, resource)
			}
		}
		named := func(ids ...semreg.ResourceID) bool {
			return slices.ContainsFunc(snapshot.Resources, func(one semreg.Resource) bool {
				return owner(one) && slices.Contains(ids, one.ResourceID)
			})
		}
		for _, relation := range snapshot.Relations {
			if named(relation.From, relation.To) {
				held.relations = append(held.relations, relation)
			}
		}
		for _, absence := range snapshot.RelationAbsences {
			if named(absence.Resource) {
				held.absences = append(held.absences, absence)
			}
		}
	}
	return asset, held, true
}

// Capture and commit are serialized across this factory's declarations because
// SemReg accepts changes to shared graph records at their next revision.
func (i *instance) lockStoragePublication() func() {
	if i.storageMu == nil {
		return func() {}
	}
	i.storageMu.Lock()
	return i.storageMu.Unlock
}

// commitOwners commits the batch together with what is due of the declaration.
// It is false when nothing is due or the host refuses the batch: the caller then
// commits the batch alone, so the observations of the frame are not lost with
// the declaration, which stays due.
func (i *instance) commitOwners(ctx context.Context, session semdriver.Session, batch semreg.PublicationBatch, samples []semdriver.Sample) bool {
	if i.ownersPublished || i.config.Options.Profile == ProfileGree {
		return false
	}
	unlock := i.lockStoragePublication()
	defer unlock()
	due := i.dueOwners(ctx, session)
	if due.empty() {
		return false
	}
	batch.ResourceUpserts = inResourceOrder(batch.ResourceUpserts, due.resources...)
	batch.RelationUpserts, batch.RelationWithdrawals = due.relations, due.withdrawals
	batch.AbsenceWithdrawals = due.absenceWithdrawals
	digest, err := batch.ComputedDigest()
	if err != nil {
		return false
	}
	batch.BatchDigest = digest
	i.ownersPublished = commitPublication(ctx, session, batch, samples)
	return i.ownersPublished
}
