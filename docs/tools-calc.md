# Exact Calculator Tool Suite (`tools/calc`)

Loom's built-in `tools/calculator` currently evaluates expressions inside a
restricted `go.starlark.net` runtime. This document specifies a replacement:
a zero-dependency exact arithmetic, unit conversion, and calendar date math
core paired with a three-tool Loom adapter package (`tools/calc`).

## Motivation

Models routinely make mistakes on decimal arithmetic (`0.1 + 0.2`), large
integer powers (`2^64`), binary vs. decimal unit conversions (`GiB` vs. `MB`),
and calendar/DST date math. The Starlark-based `tools/calculator` solves basic
expression evaluation, but has several drawbacks:

- **Unversioned upstream dependency**: `go.starlark.net` does not publish
  semver tags, producing constant pseudo-version churn in `go.mod`.
- **Floating-point rounding**: Starlark division and decimal literals use IEEE
  754 `float64`, so `0.1 + 0.2` produces `0.30000000000000004`.
- **Syntax friction**: Starlark has no `**` or `^` exponentiation operator,
  which models frequently emit despite prompt instructions.
- **Missing everyday math domains**: Unit conversion and calendar date math
  are outside the scope of a raw expression evaluator.

The design is inspired by `@magpie-community/tools-calc` and adapted to Go's
standard library (`math/big`, `time`, `encoding/json/v2`) and Loom's tool
contract conventions.

## Architecture and Package Split

The implementation is split into two layers with a strict one-way dependency:

1. **Zero-dependency core (`calc`)**
   - Uses only the Go standard library (`context`, `fmt`, `math/big`, `strings`,
     `time`).
   - No dependency on `loom`, OpenTelemetry, or third-party packages.
   - May live initially as an importable package (or standalone module
     `github.com/loomagent/calc`) so non-Loom Go callers can reuse it directly.
   - Exposes deterministic, `context.Context`-aware functions:
     `Evaluate`, `Convert`, and `ComputeDate` (plus formatting helpers).

2. **Loom adapter (`tools/calc`)**
   - Wraps the core in Loom `ArgsContract` / `NewArgsTool` constructors:
     - `NewEval(opts ...Option) *loom.Tool` (`calc_eval`)
     - `NewConvert(opts ...Option) *loom.Tool` (`calc_convert`)
     - `NewDate(opts ...Option) *loom.Tool` (`calc_date`)
     - `NewAll(opts ...Option) []*loom.Tool`
   - Enforces `DefaultTimeout` (`10 * time.Second`, overridable via
     `WithTimeout`), emits OpenTelemetry spans under tracer
     `github.com/loomagent/loom/tools/calc`, and marshals structured JSON
     responses with `encoding/json/v2`.
   - Accepts `WithClock(func() time.Time)` and
     `WithDefaultLocation(*time.Location)` for deterministic tests and host
     timezone defaults.

## Core Design Decision: Pure Rational Arithmetic (v1)

Every numeric computation in `calc_eval` and `calc_convert` operates strictly
in $\mathbb{Q}$ using Go's `*big.Rat` (always normalized to lowest terms with
denominator $> 0$).

- **Single invariant**: Intermediate values are never approximated through
  `float64`. Rounding happens only once, when rendering the `decimal` string
  to `places` digits.
- **Explicit precision signaling**: Responses always include both `exact`
  (integer or reduced fraction `n/d`) and `decimal`, plus `"rounded": true`
  only when the decimal representation was truncated at `places`.
- **Explicit v1 non-goal**: Irrational and transcendental operations (`sqrt`,
  `log`, `sin`, `cos`, `pi`, `e`, and non-integer exponents such as `2 ^ 0.5`)
  are intentionally omitted. Keeping v1 strictly rational avoids mixed-mode
  precision surprises, eliminates numerical-analysis edge cases, and keeps the
  core small and dependency-free. Requests for fractional exponents or
  unsupported functions fail with a clear message stating that `calc_eval`
  performs exact rational arithmetic. If scientific floating-point functions
  are needed later, they should be introduced as a separate opt-in mode or
  tool without weakening the exact-rational contract.

---

## Tool 1: `calc_eval`

Evaluates a mathematical expression exactly in $\mathbb{Q}$.

### Arguments

| Field | Type | Required | Constraints / Default |
| --- | --- | --- | --- |
| `expression` | `string` | yes | Trimmed, non-blank, max 4096 bytes |
| `places` | `integer` | no | Default `20`, range `0..1000` |

### Grammar and Precedence

Parsed by a hand-written recursive-descent (Pratt) parser with no statements,
variables, assignments, loops, lambdas, or attribute access.

From lowest to highest precedence:

1. Additive (left-associative): `+`, `-`
2. Multiplicative (left-associative): `*`, `/`, `%`
   - `/` and `%` return a division-by-zero error when the divisor is `0`.
   - `%` is truncated remainder: $a \bmod b = a - b \cdot \operatorname{trunc}(a / b)$.
3. Unary prefix: `+`, `-`
   - Lower precedence than exponentiation, matching standard mathematics and
     Python: `-2^2 == -(2^2) == -4`, while `(-2)^2 == 4`.
4. Exponentiation (right-associative): `^` and `**`
   - `2^3^2 == 2^(3^2) == 512`.
   - Exponent must be an integer (`denom == 1`). Negative integer exponents
     invert the base (`2^-3 == 1/8`); `0^0 == 1`; `0^-n` is division by zero.
5. Primary: numeric literal, `( expression )`, `func(arg1, ...)`

### Number Literals

- Integers and decimals: `42`, `3.14`, `.5`, `1_000_000`, `1_000.25`
- Scientific notation: `1e9`, `6.02e-23`, `1.5E+3` (exact conversion to
  `*big.Rat`; literal exponent bounded to `[-10000, 10000]`)
- Integer base prefixes: `0x1F`, `0b1010_0101`, `0o755` (underscores allowed)

### Built-in Functions

| Function | Arity | Semantics |
| --- | --- | --- |
| `abs(x)` | 1 | Absolute value |
| `floor(x)` | 1 | Greatest integer $\le x$ |
| `ceil(x)` | 1 | Least integer $\ge x$ |
| `round(x)` | 1 | Nearest integer, ties half away from zero |
| `trunc(x)` | 1 | Truncate toward zero |
| `fact(n)` | 1 | Exact factorial $n!$ for integer $0 \le n \le 5000$ |
| `min(x, ...)` | $\ge 1$ | Minimum value |
| `max(x, ...)` | $\ge 1$ | Maximum value |
| `gcd(x, ...)` | $\ge 1$ | Non-negative greatest common divisor (integers only) |
| `lcm(x, ...)` | $\ge 1$ | Non-negative least common multiple (integers only; `0` if any arg is `0`) |

### Response Format

```json
{
  "expression": "0.1 + 0.2",
  "exact": "3/10",
  "decimal": "0.3"
}
```

When the decimal does not terminate within `places`:

```json
{
  "expression": "1 / 3",
  "exact": "1/3",
  "decimal": "0.33333333333333333333",
  "rounded": true
}
```

Decimal formatting rules:
- Rounded half away from zero at `places` fractional digits.
- Trailing fractional zeros are stripped (`12.00` → `12`, `0.50` → `0.5`).
- Zero is always rendered as `"0"` (never `"-0"`).
- `exact` is `"n"` when denominator is `1`, otherwise `"n/d"`.

### Resource Limits and Cancellation

All limits are enforced before allocating large numbers, and `ctx.Err()` is
checked at every AST node, exponentiation step, factorial iteration, and
before decimal formatting:

| Guard | Limit | Purpose |
| --- | --- | --- |
| Input length | `4096` bytes | Bounds lexing and AST size |
| AST nesting depth | `64` | Prevents stack exhaustion |
| Literal scientific exponent | `[-10000, 10000]` | Prevents `1e999999999` allocation |
| Power exponent magnitude | `\|e\| <= 100000` | Caps exponentiation loop |
| Intermediate bit length | `1_000_000` bits (~300k digits) | Prevents memory blowup from e.g. `1000000^100000` |
| Factorial input | `0 <= n <= 5000` | Caps factorial time and memory |
| Decimal places | `0 <= places <= 1000` | Caps output formatting size |

When `ctx` is canceled or times out, evaluation returns an error wrapping
`context.Cause(ctx)`.

---

## Tool 2: `calc_convert`

Converts a quantity between units with exact rational factors.

### Arguments

| Field | Type | Required | Constraints / Default |
| --- | --- | --- | --- |
| `value` | `string` | yes | Any valid `calc_eval` expression (e.g. `"1.5"`, `"3 * 1024"`) |
| `from` | `string` | yes | Trimmed source unit symbol |
| `to` | `string` | yes | Trimmed target unit symbol |
| `places` | `integer` | no | Default `20`, range `0..1000` |

### Supported Dimensions and Units

Unit symbols are **case-sensitive** where standard symbols collide (`MB` vs.
`Mb`, `kB` vs. `kb`, `B` vs. `bit`).

| Dimension | Units | Exact Base Reference |
| --- | --- | --- |
| Data | `bit`, `B`, `kB`, `MB`, `GB`, `TB` ($1000^n$), `KiB`, `MiB`, `GiB`, `TiB` ($1024^n$), `kb`, `Mb`, `Gb` (decimal bits) | `1 bit` (`1 B = 8 bit`) |
| Time | `ns`, `us` (`µs`), `ms`, `s`, `min`, `h`, `d`, `wk` | `1 s` |
| Length | `nm`, `um` (`µm`), `mm`, `cm`, `m`, `km`, `in`, `ft`, `yd`, `mi`, `nmi` | `1 m` (`1 in = 254/10000 m`, `1 nmi = 1852 m`) |
| CSS | `px`, `pt`, `pc` | `1 px` (`1 pt = 4/3 px`, `1 pc = 16 px`) |
| Mass | `mg`, `g`, `kg`, `t`, `oz`, `lb` | `1 g` (`1 lb = 45359237/100000 g`, `1 oz = 1/16 lb`) |
| Angle | `deg`, `turn`, `grad` | `1 deg` (`1 turn = 360 deg`, `1 grad = 9/10 deg`) |
| Temperature | `C`, `F`, `K` | Affine exact rational via Kelvin (`K = C + 27315/100`, `K = (F - 32) * 5/9 + 27315/100`) |

Notes:
- `rad` is intentionally omitted in v1 because $\pi$ is irrational.
- CSS (`px`, `pt`, `pc`) is kept as its own dimension so models do not
  accidentally convert CSS pixels into physical meters.
- Converting between incompatible dimensions returns a clear error naming both
  dimensions (e.g. `cannot convert mass (kg) to length (km)`). Unknown units
  return an error listing the valid units.

### Response Format

```json
{
  "exact": "16777216/15625",
  "decimal": "1073.741824",
  "unit": "MB"
}
```

(`"rounded": true` is included if truncated at `places`.)

---

## Tool 3: `calc_date`

Performs real-calendar, timezone-aware date math without network access.

### Arguments

| Field | Type | Required | Constraints / Default |
| --- | --- | --- | --- |
| `date` | `string` | no | Default `"now"`. Accepts ISO 8601 date (`2026-10-16`), local datetime (`2026-10-16T09:30`, `2026-10-16 09:30:00`), RFC 3339 with offset/Z, unix seconds (`\|v\| < 1e12`), or unix milliseconds (`\|v\| >= 1e12`) |
| `add` | `string` | no | Human duration (`"3d 4h"`, `"-90m"`, `"1y 2mo"`, `"-2w"`) or ISO 8601 duration (`"P1DT2H"`, `"-P1M"`) |
| `to` | `string` | no | Second date (same formats as `date`); computes elapsed and calendar difference from `date` (after `add`) to `to` |
| `timeZone` | `string` | no | IANA timezone name (e.g. `"Asia/Shanghai"`, `"Europe/Berlin"`). Defaults to `WithDefaultLocation` or UTC |

### Calendar and DST Semantics

1. **Timezone loading**: Uses `time.LoadLocation`. Hosts deploying in minimal
   containers without system zoneinfo should import `_ "time/tzdata"`.
2. **Clamped month/year addition**: Go's `time.Time.AddDate(0, 1, 0)` overflows
   `Jan 31` to `Mar 3`. `calc_date` explicitly clamps the day to the last day
   of the target month (`2026-01-31 + 1mo` → `2026-02-28`; `2024-01-31 + 1mo`
   → `2024-02-29`).
3. **Wall-clock days across DST**: Whole weeks and days (`w`, `d`) advance on
   the timezone's wall calendar so adding `1d` across a DST transition keeps
   the same local wall clock time (`09:00` → `09:00`). Fractional days and
   sub-day units (`h`, `m`, `s`, `ms`) advance in exact elapsed
   `time.Duration`.
4. **DST gap/fold behavior**: Nonexistent wall times during a spring-forward
   gap resolve forward to the next valid local instant; ambiguous wall times
   during a fall-back fold follow Go's `time.Date` deterministic resolution.
5. **`between` decomposition**: Computes both exact elapsed totals (`days`,
   `hours`, `minutes`, `seconds`, `ms`, signed) and calendar breakdown
   (`calendar`, e.g. `"1y 2mo 3d 4h"`, using the same clamped calendar addition
   so `add` and `between` remain consistent).

### Response Format

```json
{
  "iso": "2026-10-16T01:30:00Z",
  "local": "2026-10-16T09:30:00+08:00",
  "timeZone": "Asia/Shanghai",
  "weekday": "Friday",
  "isoWeek": "2026-W42",
  "dayOfYear": 289,
  "unix": 1792114200,
  "unixMs": 1792114200000
}
```

When `to` is provided, the response additionally includes `"to"` (same shape)
and `"between"`:

```json
{
  "calendar": "1mo 2d 4h",
  "days": 33.166666666666664,
  "hours": 796,
  "minutes": 47760,
  "seconds": 2865600,
  "ms": 2865600000
}
```

(`local` and `timeZone` are included whenever a non-UTC timezone is active.)

---

## Relation to Existing Loom Tools & Migration Plan

- **`tools/gettime`**: Kept unchanged. `get_time` is a zero-argument clock
  fixed to `Asia/Shanghai` so a model cannot override an application's display
  timezone. `calc_date` complements it for calendar arithmetic, timezone
  conversion, and date differences.
- **`tools/calculator` migration**:
  1. Implement the zero-dependency `calc` core and `tools/calc` adapter
     (`calc_eval`, `calc_convert`, `calc_date`) with comprehensive unit and
     contract tests (including DoS bounds, `ctx` cancellation, DST transitions,
     leap years, and `internal/toolcontract` schema compliance).
  2. Replace `tools/calculator`'s Starlark engine with `calc.Evaluate` (or
     deprecate `tools/calculator` in favor of `tools/calc`) and remove
     `go.starlark.net` from `go.mod` / `go.sum`.
  3. Note intentional behavioral changes from Starlark in release notes:
     exact rational output, support for `**`/`^`, and removal of Starlark
     scripting constructs (`lambda`, comprehensions) and `math.sqrt`/`math.pow`.

## Testing Strategy

- **Exactness & grammar**: Decimal/fraction identities (`0.1 + 0.2 == 3/10`),
  operator precedence (`-2^2`, `2^3^2`), base literals, underscores, all
  built-in functions, rounding half away from zero, trailing zero trimming.
- **Security & DoS**: Refusal of invalid syntax, unknown identifiers,
  non-integer exponents, division by zero, oversized input/depth/exponent/
  bit-length/factorial, and immediate termination on canceled `ctx`.
- **Unit conversions**: All 7 dimensions, binary vs. decimal data units,
  case sensitivity (`MB` vs. `Mb`), affine temperature round-trips (`C <-> F <-> K`),
  expression inputs (`3*1024`), dimension mismatch errors.
- **Calendar & DST**: Leap years (`Feb 29`), end-of-month clamping (`Jan 31 + 1mo`),
  spring-forward and fall-back DST transitions (`America/New_York`,
  `Europe/Berlin`), negative durations, ISO 8601 durations, unix sec vs. ms
  disambiguation, deterministic clock injection via `WithClock`.
- **Loom contract**: `ArgsContract` validation, `DefaultTimeout` /
  `WithTimeout`, OpenTelemetry spans, `ToolRegistry` registration.
