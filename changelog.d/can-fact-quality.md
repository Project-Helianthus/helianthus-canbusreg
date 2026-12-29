# Declared facts of a CAN battery or a Gree VRF reach a consumer

- Every fact of the CAN driver had the quality `candidate` and `unpromoted`,
  so a consumer showed none of them.
- A fact is now `qualified` when its row is a read row of the
  [Gree VRF thermal correspondence](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/mappings/gree-vrf-can-thermal-v1.md),
  or a row that the
  [storage mapping gate](https://github.com/Project-Helianthus/helianthus-canbusreg/blob/main/driverdata/families/mapping-gates/growatt-bms-can-storage.md)
  grades Proven or lists under its qualified pack observations. This qualifies
  the mapping of the row, not a family, a model or a hardware test. The fact
  has the quality reason `declared_by_specification`.
- A qualified fact is also `promoted` when its element has a Matter or eeBUS
  source, as the
  [promotion rule](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/driver-contract.md#3-qualification)
  asks. Ampere-hour capacities, cell voltage extrema, the charge direction and
  the terminal-unit mode, operation and fault stay `unpromoted`.
- A row graded Hypothesis keeps its quality: all of the addressed monitor, the
  state of charge and temperature of LINK, and the release-11 PCS temperature.
- A Gree VRF fact is withdrawn at once when a later record of its point gives no
  value, such as a running capacity of zero, when its unit loses its class, or
  when another device takes the address of its unit. An earlier fault bit of one
  identifier family does not return after a later one of the other family.
- A profile word in an addressed Gree VRF frame withdraws nothing where the data
  family has given the unit its class: such a frame names its destination and not
  its sender. The setting path is unchanged: such a word without an indoor class
  still ends the sending of settings to the unit.
- A Gree VRF non-halt fault that follows a clear state of the other identifier
  family, or a fault bit that is no longer fresh, has the time of its flag and also
  cites the frame of the flag. After it, a state without the flag waits for a new
  record of the fault bit. Until then each set flag of either family counts: a clear
  or aged flag of one family does not end the fault of the other, which keeps its
  own time.
- When a Gree VRF fault state depends on both the overall bit and the non-halt
  flag, it ages from the earlier receipt. A fresh set overall bit establishes
  a fault on its own. A fresh clear overall bit needs a fresh flag.
- The operating mode of an indoor unit waits for the power state of the device
  that has the address now, not that of an earlier one.
- The operating status of a Growatt pack is withdrawn at soft start, which has
  no operating status.
- A withdrawal that the host refuses, of a Gree VRF or a Growatt fact, stays due
  until the host takes it or a new value of the same fact.
- Direction marks, validity and the configured cache age are preserved.
