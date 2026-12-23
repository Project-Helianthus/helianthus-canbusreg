# A CAN battery declares its native values as retained points

- A Growatt V1.04, V1.08, addressed monitor, PCS or LINK battery declares a
  retained native point for each documented numeric value that has a unit with
  a native family. Temperatures are in kelvin.
- A point is read from the last received frame and sends nothing. It is
  labelled by its register name and, where the value has a number, its index.
  Texts, identifiers, bit words and ampere-hour values have no point.
- A V1.04, PCS or LINK point is stale after `cache_age`. A V1.08 or monitor
  point has unknown freshness, because no retention time is established for
  these profiles.
