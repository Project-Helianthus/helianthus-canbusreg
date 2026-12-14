The Growatt low-voltage BMS CAN storage mapping now maps the pack cycle count
to `storage.state.cycle_count` for the V1.04, standard PCS, extended PCS, gauge
and parallel PCS selectors, with the native count unchanged and each selector's
qualifiers and evidence grade kept. A module report of the count stays
withheld as not the pack. The registry's copy of the element catalog gains that
one entry, and the mapping validator and its tests follow. This is a mapping
and validation correction only: driver behavior, live operations and
qualification do not change.
