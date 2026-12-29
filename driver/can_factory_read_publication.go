package driver

import (
	"cmp"
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
)

// holdReadSubjects keeps, for the record about to be published, the service and
// read capability that the row binding of each candidate names.
func (i *instance) holdReadSubjects(evals map[string]roweval.Evaluation) {
	reads := make(map[semreg.CandidateID]roweval.Subject, len(evals))
	for _, ev := range evals {
		if ev.Candidate != nil && ev.Subject != nil {
			reads[ev.Candidate.CandidateID] = *ev.Subject
		}
	}
	h := greeHoldOf(i)
	h.mu.Lock()
	h.reads = reads
	h.mu.Unlock()
}

// publicationBatchFor is the batch of one record: its facts, the graph records
// they name, and the read service and capability of each resource they are about.
func (i *instance) publicationBatchFor(evidence canbusreg.Evidence, facts []semreg.FactCandidate) (semreg.PublicationBatch, error) {
	batch, err := i.publicationBatch(evidence, facts)
	if err != nil {
		return batch, err
	}
	read := facts
	if i.config.Options.Profile == ProfileGree {
		read = i.greeReadPaths(facts)
		batch.BindingUpserts = publicationBindings(string(i.key), batch.AssetID, batch.SourceID, batch.SourceEpochID, read)
		batch.ResourceUpserts, batch.RelationUpserts = i.greeRecords()
		batch.IdentityLinkUpserts = i.greeIdentityLinks(batch.AssetID, read)
	}
	batch.ServiceUpserts, batch.CapabilityUpserts = i.readInstances(batch, read)
	digest, err := batch.ComputedDigest()
	if err != nil {
		return semreg.PublicationBatch{}, err
	}
	batch.BatchDigest = digest
	return batch, nil
}

// greeReadPaths returns the facts with the binding each was read through. The
// candidate of a certified inference names no binding, but the point behind it
// was read on the binding of its resource. The result only selects bindings; the
// published candidates keep their own provenance.
func (i *instance) greeReadPaths(facts []semreg.FactCandidate) []semreg.FactCandidate {
	h := greeHoldOf(i)
	h.mu.Lock()
	defer h.mu.Unlock()
	bindings := make(map[semreg.ResourceID]semreg.NativeBindingID, len(h.bindings))
	for binding, resource := range h.bindings {
		bindings[resource] = binding
	}
	out := slices.Clone(facts)
	for n := range out {
		if binding, ok := bindings[factResource(out[n])]; ok && out[n].BindingID == nil {
			out[n].BindingID = &binding
		}
	}
	return out
}

// readInstances is one read service and one read capability for each resource
// the facts are about, on the binding that supplies it. Every member is the same
// for each record of a session, so a repeated declaration changes nothing. The
// pair ends with its binding: a reading that is missing or withdrawn is a matter
// of its fact, and the host refuses an identifier it has withdrawn.
func (i *instance) readInstances(batch semreg.PublicationBatch, facts []semreg.FactCandidate) ([]semreg.ServiceInstance, []semreg.CapabilityInstance) {
	h := greeHoldOf(i)
	h.mu.Lock()
	reads := h.reads
	h.mu.Unlock()
	services, capabilities := []semreg.ServiceInstance{}, []semreg.CapabilityInstance{}
	declared := map[semreg.ResourceID]bool{}
	for _, fact := range facts {
		subject, resource := reads[fact.CandidateID], factResource(fact)
		if subject.Capability.ID == "" || resource == "" || fact.BindingID == nil || declared[resource] {
			continue
		}
		at := slices.IndexFunc(batch.BindingUpserts, func(one semreg.NativeBinding) bool { return one.BindingID == *fact.BindingID })
		if at < 0 {
			continue
		}
		declared[resource] = true
		binding := batch.BindingUpserts[at]
		service := semreg.ServiceInstance{
			InstanceID: semreg.ServiceInstanceID("service." + string(resource)), AssetID: binding.AssetID,
			Definition: portalDefinition(subject.Service.Pack, subject.Service.ID),
			BindingID:  binding.BindingID, SourceEpochID: binding.SourceEpochID, DriverGeneration: binding.DriverGeneration,
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
			Revision: "1", Resource: &resource,
		}
		services = append(services, service)
		capabilities = append(capabilities, semreg.CapabilityInstance{
			InstanceID: semreg.CapabilityInstanceID("capability." + string(resource)), AssetID: binding.AssetID,
			ServiceInstance: service.InstanceID,
			Definition:      portalDefinition(subject.Capability.Pack, subject.Capability.ID),
			BindingID:       binding.BindingID, SourceEpochID: binding.SourceEpochID, DriverGeneration: binding.DriverGeneration,
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
			Constraints: []semreg.TypedField{}, ActivationEvidence: []semreg.EvidenceRef{binding.NativeResource},
			Revision: "1",
		})
	}
	slices.SortFunc(services, func(a, b semreg.ServiceInstance) int { return cmp.Compare(a.InstanceID, b.InstanceID) })
	slices.SortFunc(capabilities, func(a, b semreg.CapabilityInstance) int { return cmp.Compare(a.InstanceID, b.InstanceID) })
	return services, capabilities
}

// factResource is the resource a published fact is about: the text of its one
// dimension.
func factResource(fact semreg.FactCandidate) semreg.ResourceID {
	if len(fact.Key.Dimensions) != 1 || fact.Key.Dimensions[0].Value.Text == nil {
		return ""
	}
	return semreg.ResourceID(*fact.Key.Dimensions[0].Value.Text)
}
