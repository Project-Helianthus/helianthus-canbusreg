# CAN readings have their read service and capability

- Each resource that a CAN instance publishes a fact about now has one read
  service and one read capability, for example `storage.service.pack` with
  `storage.capability.read.pack` or `thermal.service.zone` with
  `thermal.capability.read.zone`. The definitions are those of the row that
  gives the fact, and both records name the binding of that reading.
- This covers Gree zones, systems, refrigerant circuits and equipment, and
  Growatt packs, LINK modules and cells. A resource without an admitted reading
  has neither record.
- The pair stays while its session runs, also when a reading is missing or
  withdrawn, and ends with the session. It gives no control action.
