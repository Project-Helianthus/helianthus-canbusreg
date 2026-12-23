The CAN driver declares, parses and checks the startup flags of its families.
A host calls `Factory.BindFlags` on its flag set and reads one record per
configured instance, with the reason for each refused one. The flag names,
defaults, help and refusals are those of the gateway, `-fieldbus-instances`
included.
