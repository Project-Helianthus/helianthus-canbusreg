# A Gree VRF unit declares its named numbers as retained points

- A configured Gree VRF unit declares a retained native point for each numeric
  register that has a point name on the protocol pages:
  `indoor_air_temperature`, `temperature_setpoint`, `relative_humidity`,
  `wired_remote_humidity` and `module_running_capacity`. Temperatures are in
  kelvin, the others are ratios.
- The points of a unit appear once its data-family registers have reported a
  device identifier with a known class. They are labelled by that class and by
  the number of the unit within it, so indoor units and outdoor modules stay
  apart.
- A point is read from the last received frame and sends nothing. It is stale
  after `cache_age` and when another device takes the address.
