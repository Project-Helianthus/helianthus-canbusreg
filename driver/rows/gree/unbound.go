package gree

const (
	compressor          = "compressor"
	electricalPower     = "electrical power"
	electricalEnergy    = "electrical energy"
	shaftRateStatement  = "statement that operating frequency in Hz is shaft rotation rate"
	powerMeasurementGap = "exact measurement point and flow direction"
	energyCounterGap    = "exact counter scope, period, and reset behavior"
)

var unboundPoints = map[Coordinate]struct {
	subject string
	missing string
}{
	{0x28, 0x89, bytePoint}: {compressor, shaftRateStatement},
	{0x28, 0xb3, bytePoint}: {compressor, shaftRateStatement},
	{0x28, 0xc1, bytePoint}: {compressor, shaftRateStatement},
	{0x14, 0x04, bytePoint}: {electricalPower, powerMeasurementGap},
	{0x14, 0x06, bytePoint}: {electricalEnergy, energyCounterGap},
	{0x14, 0x08, bytePoint}: {electricalEnergy, energyCounterGap},
	{0x14, 0x0a, bytePoint}: {electricalEnergy, energyCounterGap},
	{0x14, 0x0c, bytePoint}: {electricalEnergy, energyCounterGap},
	{0x14, 0x10, bytePoint}: {electricalEnergy, energyCounterGap},
	{0x14, 0x14, bytePoint}: {electricalPower, powerMeasurementGap},
}
