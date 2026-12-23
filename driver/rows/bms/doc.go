// Package bms defines native rows and SemReg storage bindings for the Growatt
// low-voltage BMS CAN V1.04 and V1.08 profiles, the separately selected common
// field projection, and the extended addressed monitor profile. Each table
// evaluates only its own profile's frames. The common projection uses only the
// selected member or aggregate scope and does not select a revision.
//
// ResourceRows and RelationRows define the BMS battery, module and cell
// resources and the system-to-battery, battery-to-pack and pack-to-interface
// relations. V1.04, V1.08 and the addressed monitor bind cell voltage extrema
// when the cell subject is resolved; V1.04 and the monitor also bind maximum
// cell temperature with a resolved cell subject. V1.08 average_temperature
// binds to the pack instead. The V1.08 0x324 serial response has native rows
// selected by the frame number's layout.
//
// The V1.04, V1.08 and common current limits and the monitor's permitted
// currents bind to the storage current limits. The capacities and cycle count of
// 0x314 and of the monitor bind to the remaining and full-charge capacity and
// the cycle count.
//
// V1.04 and V1.08 publication includes charge-positive pack power from
// same-frame voltage and current, the operating-state crosswalk, the charge
// direction, and protection and warning. V1.04 reads both conditions from
// 0x312. V1.08 names their bits in 0x312 and 0x323 and states clear only with a
// clear frame of each (EvaluateV108Publication). V1.04 publication also lists
// the faults by name. The native status words and named bits retain the
// individual observations. The monitor's charge direction is its work mode.
// Unstated lists the candidates a frame leaves without a value: standby, a
// static work mode, and a V1.08 condition that only one clear frame supports.
//
// # Native-only values
//
// These fields keep their native rows and evidence but produce no SemReg
// candidate:
//
//   - Common projection protection_flags and warning_flags stay raw without a
//     selected revision.
//   - charge_voltage_limit: the storage pack has no charge voltage limit.
//   - The charge_enable, discharge_enable and force_charge_request bits have no
//     SemReg interlock condition class.
//   - The per-cell voltages of 0x315 to 0x318 and of the monitor: the storage
//     pack has no per-cell voltage element.
//   - Monitor usoc, soh and asoc: the scale is specified but the unit is not.
//     Monitor protection/alarm, system fault, other error and hardware error
//     code bytes and named subfields: no severity mapping is assigned.
//   - Monitor cumulative_incoming_charge, cumulative_outgoing_charge,
//     cumulative_incoming_energy and cumulative_outgoing_energy: the integer
//     byte order is unqualified, so the four-byte spans remain raw.
//   - V1.08 derating_reason and its named bits: no storage element is defined.
//     V1.08 0x322 highest_cell_temperature, lowest_cell_temperature and their
//     indices: no binding associates these temperature extrema with SemReg
//     cell subjects.
package bms
