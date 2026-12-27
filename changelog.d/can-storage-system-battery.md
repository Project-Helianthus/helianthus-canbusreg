A CAN battery instance can name its storage system and battery with the options
`system` and `battery`. With both, the driver publishes the relation from the
system to the battery, and withdraws it when the operator changes or removes a
label. The driver does not say which packs a battery has, because no CAN profile
reports it. The CAN storage mapping gate states the relation and gives the
missing evidence for each profile.
