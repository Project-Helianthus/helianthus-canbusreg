# A battery on CAN reports its active faults by name

- A Growatt V1.04 battery publishes `storage.status.faults` and
  `storage.status.charge_faults` from the protection bits of frame `0x312`:
  over-temperature, under-temperature, the charge faults of the battery, and
  `unspecified` for the conditions the catalog does not name.
- A frame without a protection bit publishes two empty lists, so a fault that
  has gone away is cleared. `storage.status.protection` and
  `storage.status.warning` are unchanged, and warning bits are no faults.
- The module requires the SemReg revision that accepts an empty set.
