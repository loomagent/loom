package calc

import (
	"context"
	"fmt"
	"math/big"
	"strings"
)

// ConvertResult is the formatted output of an exact unit conversion.
type ConvertResult struct {
	Exact   string `json:"exact"`
	Decimal string `json:"decimal"`
	Unit    string `json:"unit"`
	Rounded bool   `json:"rounded,omitempty"`
}

type unitDimension string

const (
	dimData        unitDimension = "data"
	dimTime        unitDimension = "time"
	dimLength      unitDimension = "length"
	dimCSS         unitDimension = "css"
	dimMass        unitDimension = "mass"
	dimAngle       unitDimension = "angle"
	dimTemperature unitDimension = "temperature"
)

type unitSpec struct {
	dim    unitDimension
	factor *big.Rat // linear multiplier to base unit; nil for affine temperature
}

// Convert evaluates value as an exact rational expression and converts it from
// fromUnit to toUnit using exact rational factors.
func Convert(ctx context.Context, valueExpr, fromUnit, toUnit string, places int) (ConvertResult, error) {
	if err := validatePlaces(places); err != nil {
		return ConvertResult{Exact: "", Decimal: "", Unit: "", Rounded: false}, err
	}
	from := strings.TrimSpace(fromUnit)
	to := strings.TrimSpace(toUnit)

	fromSpec, ok := lookupUnit(from)
	if !ok {
		return ConvertResult{Exact: "", Decimal: "", Unit: "", Rounded: false}, fmt.Errorf("%w: unknown unit %q (%s)", ErrSyntax, from, supportedUnitsHelp())
	}
	toSpec, ok := lookupUnit(to)
	if !ok {
		return ConvertResult{Exact: "", Decimal: "", Unit: "", Rounded: false}, fmt.Errorf("%w: unknown unit %q (%s)", ErrSyntax, to, supportedUnitsHelp())
	}
	if fromSpec.dim != toSpec.dim {
		return ConvertResult{Exact: "", Decimal: "", Unit: "", Rounded: false}, fmt.Errorf("%w: cannot convert %s (%s) to %s (%s)", ErrSyntax, fromSpec.dim, from, toSpec.dim, to)
	}

	val, err := EvaluateRat(ctx, valueExpr)
	if err != nil {
		return ConvertResult{Exact: "", Decimal: "", Unit: "", Rounded: false}, err
	}

	var converted *big.Rat
	if fromSpec.dim == dimTemperature {
		converted = convertTemperature(val, from, to)
	} else {
		base := new(big.Rat).Mul(val, fromSpec.factor)
		converted = new(big.Rat).Quo(base, toSpec.factor)
	}
	if bitErr := checkRatBitLen(converted); bitErr != nil {
		return ConvertResult{Exact: "", Decimal: "", Unit: "", Rounded: false}, bitErr
	}

	formatted, err := FormatRat(ctx, converted, places)
	if err != nil {
		return ConvertResult{Exact: "", Decimal: "", Unit: "", Rounded: false}, err
	}
	return ConvertResult{
		Exact:   formatted.Exact,
		Decimal: formatted.Decimal,
		Unit:    to,
		Rounded: formatted.Rounded,
	}, nil
}

func convertTemperature(val *big.Rat, from, to string) *big.Rat {
	if from == to {
		return new(big.Rat).Set(val)
	}
	offset := big.NewRat(27315, 100)
	fiveNinths := big.NewRat(5, 9)
	nineFifths := big.NewRat(9, 5)
	thirtyTwo := big.NewRat(32, 1)

	var kelvin *big.Rat
	switch from {
	case "K":
		kelvin = new(big.Rat).Set(val)
	case "C":
		kelvin = new(big.Rat).Add(val, offset)
	case "F":
		shifted := new(big.Rat).Sub(val, thirtyTwo)
		kelvin = new(big.Rat).Add(new(big.Rat).Mul(shifted, fiveNinths), offset)
	}

	switch to {
	case "K":
		return kelvin
	case "C":
		return new(big.Rat).Sub(kelvin, offset)
	case "F":
		celsius := new(big.Rat).Sub(kelvin, offset)
		return new(big.Rat).Add(new(big.Rat).Mul(celsius, nineFifths), thirtyTwo)
	default:
		return kelvin
	}
}

func lookupUnit(symbol string) (unitSpec, bool) {
	if spec, ok := lookupDataUnit(symbol); ok {
		return spec, true
	}
	if spec, ok := lookupTimeUnit(symbol); ok {
		return spec, true
	}
	if spec, ok := lookupLengthUnit(symbol); ok {
		return spec, true
	}
	if spec, ok := lookupMassOrCSSOrAngleUnit(symbol); ok {
		return spec, true
	}
	switch symbol {
	case "C", "F", "K":
		return unitSpec{dim: dimTemperature, factor: nil}, true
	default:
		return unitSpec{dim: "", factor: nil}, false
	}
}

func lookupDataUnit(symbol string) (unitSpec, bool) {
	switch symbol {
	case "bit":
		return unitSpec{dim: dimData, factor: big.NewRat(1, 1)}, true
	case "B":
		return unitSpec{dim: dimData, factor: big.NewRat(8, 1)}, true
	case "kB":
		return unitSpec{dim: dimData, factor: big.NewRat(8_000, 1)}, true
	case "MB":
		return unitSpec{dim: dimData, factor: big.NewRat(8_000_000, 1)}, true
	case "GB":
		return unitSpec{dim: dimData, factor: big.NewRat(8_000_000_000, 1)}, true
	case "TB":
		return unitSpec{dim: dimData, factor: big.NewRat(8_000_000_000_000, 1)}, true
	case "KiB":
		return unitSpec{dim: dimData, factor: big.NewRat(8*1024, 1)}, true
	case "MiB":
		return unitSpec{dim: dimData, factor: big.NewRat(8*1024*1024, 1)}, true
	case "GiB":
		return unitSpec{dim: dimData, factor: big.NewRat(8*1024*1024*1024, 1)}, true
	case "TiB":
		return unitSpec{dim: dimData, factor: big.NewRat(8*1024*1024*1024*1024, 1)}, true
	case "kb":
		return unitSpec{dim: dimData, factor: big.NewRat(1_000, 1)}, true
	case "Mb":
		return unitSpec{dim: dimData, factor: big.NewRat(1_000_000, 1)}, true
	case "Gb":
		return unitSpec{dim: dimData, factor: big.NewRat(1_000_000_000, 1)}, true
	default:
		return unitSpec{dim: "", factor: nil}, false
	}
}

func lookupTimeUnit(symbol string) (unitSpec, bool) {
	switch symbol {
	case "ns":
		return unitSpec{dim: dimTime, factor: big.NewRat(1, 1_000_000_000)}, true
	case "us", "\u00b5s":
		return unitSpec{dim: dimTime, factor: big.NewRat(1, 1_000_000)}, true
	case "ms":
		return unitSpec{dim: dimTime, factor: big.NewRat(1, 1_000)}, true
	case "s":
		return unitSpec{dim: dimTime, factor: big.NewRat(1, 1)}, true
	case tokenMin:
		return unitSpec{dim: dimTime, factor: big.NewRat(60, 1)}, true
	case "h":
		return unitSpec{dim: dimTime, factor: big.NewRat(3600, 1)}, true
	case "d":
		return unitSpec{dim: dimTime, factor: big.NewRat(86400, 1)}, true
	case "wk":
		return unitSpec{dim: dimTime, factor: big.NewRat(604800, 1)}, true
	default:
		return unitSpec{dim: "", factor: nil}, false
	}
}

func lookupLengthUnit(symbol string) (unitSpec, bool) {
	switch symbol {
	case "nm":
		return unitSpec{dim: dimLength, factor: big.NewRat(1, 1_000_000_000)}, true
	case "um", "\u00b5m":
		return unitSpec{dim: dimLength, factor: big.NewRat(1, 1_000_000)}, true
	case "mm":
		return unitSpec{dim: dimLength, factor: big.NewRat(1, 1_000)}, true
	case "cm":
		return unitSpec{dim: dimLength, factor: big.NewRat(1, 100)}, true
	case "m":
		return unitSpec{dim: dimLength, factor: big.NewRat(1, 1)}, true
	case "km":
		return unitSpec{dim: dimLength, factor: big.NewRat(1_000, 1)}, true
	case "in":
		return unitSpec{dim: dimLength, factor: big.NewRat(254, 10_000)}, true
	case "ft":
		return unitSpec{dim: dimLength, factor: big.NewRat(3048, 10_000)}, true
	case "yd":
		return unitSpec{dim: dimLength, factor: big.NewRat(9144, 10_000)}, true
	case "mi":
		return unitSpec{dim: dimLength, factor: big.NewRat(1609344, 1_000)}, true
	case "nmi":
		return unitSpec{dim: dimLength, factor: big.NewRat(1852, 1)}, true
	default:
		return unitSpec{dim: "", factor: nil}, false
	}
}

func lookupMassOrCSSOrAngleUnit(symbol string) (unitSpec, bool) {
	switch symbol {
	case "px":
		return unitSpec{dim: dimCSS, factor: big.NewRat(1, 1)}, true
	case "pt":
		return unitSpec{dim: dimCSS, factor: big.NewRat(4, 3)}, true
	case "pc":
		return unitSpec{dim: dimCSS, factor: big.NewRat(16, 1)}, true
	case "mg":
		return unitSpec{dim: dimMass, factor: big.NewRat(1, 1_000)}, true
	case "g":
		return unitSpec{dim: dimMass, factor: big.NewRat(1, 1)}, true
	case "kg":
		return unitSpec{dim: dimMass, factor: big.NewRat(1_000, 1)}, true
	case "t":
		return unitSpec{dim: dimMass, factor: big.NewRat(1_000_000, 1)}, true
	case "lb":
		return unitSpec{dim: dimMass, factor: big.NewRat(45359237, 100_000)}, true
	case "oz":
		return unitSpec{dim: dimMass, factor: big.NewRat(45359237, 1_600_000)}, true
	case "deg":
		return unitSpec{dim: dimAngle, factor: big.NewRat(1, 1)}, true
	case "turn":
		return unitSpec{dim: dimAngle, factor: big.NewRat(360, 1)}, true
	case "grad":
		return unitSpec{dim: dimAngle, factor: big.NewRat(9, 10)}, true
	default:
		return unitSpec{dim: "", factor: nil}, false
	}
}

func supportedUnitsHelp() string {
	return "data: bit B kB MB GB TB KiB MiB GiB TiB kb Mb Gb; time: ns us ms s min h d wk; length: nm um mm cm m km in ft yd mi nmi; css: px pt pc; mass: mg g kg t oz lb; angle: deg turn grad; temperature: C F K"
}
