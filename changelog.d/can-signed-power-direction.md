CAN battery current and power follow the SemReg storage direction: positive
while charging. The PCS `0x313` and `0x1902` current, whose document states that
positive is charging, keeps its sign. The V1.04, V1.08, common projection,
addressed monitor and LINK current, the V1.04 pack power, and the PCS `0x326`
and `0x61X` current rows, whose documents state no direction, stay published
with the source sign and `quality.reason.direction_unstated`. A host that
evaluates the LINK or PCS bindings itself asks `link.DirectionUnstated` and
`pcs.DirectionUnstated` which rows take that reason. The module requires the
SemReg revision that carries it.
