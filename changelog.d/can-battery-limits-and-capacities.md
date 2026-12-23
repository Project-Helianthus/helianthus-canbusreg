# A battery on CAN states its current limits, capacities and charge direction

- A Growatt V1.04, V1.08 or common-projection battery and an addressed monitor
  publish `storage.limit.charge_current` and
  `storage.limit.discharge_current`.
- V1.04, V1.08 and the monitor publish `storage.capacity.remaining`,
  `storage.capacity.full_charge`, `storage.state.cycle_count` and
  `storage.status.charge_direction`. Standby and static state no direction and
  end an earlier one.
- A V1.08 battery publishes `storage.status.operating`,
  `storage.status.protection`, `storage.status.warning` and
  `storage.pack.power`. A condition is clear only when the latest `0x312` and
  `0x323` frames are both clear.
- A LINK battery publishes its full capacity as
  `storage.capacity.full_charge` and no longer writes
  `storage.capacity.charge`. A layout W `0x180B` frame also gives
  `storage.capacity.remaining` and `storage.state.cycle_count`.
- A later value of an already published fact now reaches the host after frames
  of other identifiers. The driver used the frame sequence as the fact
  revision, so the host refused the whole update.
- The storage mapping gate follows the current mapping record, covers the nine
  profiles and marks as emitted only what the driver publishes.
