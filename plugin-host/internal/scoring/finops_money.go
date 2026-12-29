package scoring

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
)

const (
	// MicrosPerUSD is the exact fixed-point scale factor (1e-6 USD = 1 micro-dollar).
	MicrosPerUSD int64 = 1_000_000

	// maxDecimalLiteralLen and maxDecimalExponent bound decimal parsing against memory DoS
	// from pathological scientific literals such as "1e9999999".
	maxDecimalLiteralLen = 128
	maxDecimalExponent   = 300
)

var (
	// ErrInvalidDecimal is returned when a decimal text representation cannot be parsed safely.
	ErrInvalidDecimal = errors.New("invalid decimal number")

	// ErrMicroUSDOverflow is returned when a monetary value exceeds int64 MicroUSD capacity.
	ErrMicroUSDOverflow = errors.New("micro-USD integer overflow")

	bigMicrosPerUSD = big.NewRat(MicrosPerUSD, 1)
	bigHundred      = big.NewInt(100)
	bigOne          = big.NewInt(1)
	bigTen          = big.NewInt(10)
)

// MicroUSD represents an exact monetary value in integer micro-dollars (1e-6 USD).
// Capacity: ±$9,223,372,036,854.775807 with zero IEEE-754 floating-point drift.
type MicroUSD int64

// MicroUSDPtr returns a heap-allocated pointer to v.
func MicroUSDPtr(v MicroUSD) *MicroUSD {
	return &v
}

// CopyMicroUSDPtr returns a deep copy of p (or nil if p is nil).
func CopyMicroUSDPtr(p *MicroUSD) *MicroUSD {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// DecimalString formats MicroUSD as an exact 6-decimal-place USD string using pure integer math.
// Never uses float64 and never emits scientific notation.
func (m MicroUSD) DecimalString() string {
	neg := m < 0
	var abs uint64
	if neg {
		// Safe for math.MinInt64 without signed overflow.
		abs = uint64(-(m + 1)) + 1
	} else {
		abs = uint64(m)
	}
	whole := abs / uint64(MicrosPerUSD)
	frac := abs % uint64(MicrosPerUSD)

	var fracBuf [6]byte
	for i := 5; i >= 0; i-- {
		fracBuf[i] = byte('0' + frac%10)
		frac /= 10
	}

	var b strings.Builder
	b.Grow(24)
	if neg {
		b.WriteByte('-')
	}
	b.WriteString(strconv.FormatUint(whole, 10))
	b.WriteByte('.')
	b.Write(fracBuf[:])
	return b.String()
}

// String implements fmt.Stringer.
func (m MicroUSD) String() string {
	return m.DecimalString()
}

// MarshalJSON encodes MicroUSD as an exact 6-decimal-place JSON number with zero float64 involvement.
func (m MicroUSD) MarshalJSON() ([]byte, error) {
	return []byte(m.DecimalString()), nil
}

// UnmarshalJSON parses a JSON number into MicroUSD losslessly via exact rational arithmetic.
func (m *MicroUSD) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 {
		return fmt.Errorf("%w: empty JSON number", ErrInvalidDecimal)
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '"' {
		return fmt.Errorf("%w: expected JSON number, got string", ErrInvalidDecimal)
	}
	r, err := ParseDecimalToRat(string(trimmed))
	if err != nil {
		return err
	}
	v, err := RatToMicroUSD(r)
	if err != nil {
		return err
	}
	*m = v
	return nil
}

// isValidDecimalLiteral validates strict decimal/scientific numeric syntax (rejects fractions like "1/3", NaN, Inf)
// and enforces safe input length (<= 128) and scientific exponent magnitude (|exp| <= 300).
func isValidDecimalLiteral(s string) bool {
	if len(s) == 0 || len(s) > maxDecimalLiteralLen {
		return false
	}
	i := 0
	if s[i] == '+' || s[i] == '-' {
		i++
		if i == len(s) {
			return false
		}
	}
	digits := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		digits++
		i++
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			digits++
			i++
		}
	}
	if digits == 0 {
		return false
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		expDigits := 0
		expAbs := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			expDigits++
			if expAbs <= maxDecimalExponent {
				expAbs = expAbs*10 + int(s[i]-'0')
			}
			i++
		}
		if expDigits == 0 || expAbs > maxDecimalExponent {
			return false
		}
	}
	return i == len(s)
}

// ParseDecimalToRat parses a decimal string (e.g. PostgreSQL NUMERIC::TEXT) into an exact *big.Rat.
func ParseDecimalToRat(s string) (*big.Rat, error) {
	trimmed := strings.TrimSpace(s)
	if !isValidDecimalLiteral(trimmed) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidDecimal, s)
	}
	r, ok := new(big.Rat).SetString(trimmed)
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrInvalidDecimal, s)
	}
	return r, nil
}

// RatToMicroUSD converts an exact USD *big.Rat to MicroUSD using commercial Half-Away-From-Zero rounding.
func RatToMicroUSD(r *big.Rat) (MicroUSD, error) {
	if r == nil || r.Sign() == 0 {
		return 0, nil
	}
	scaled := new(big.Rat).Mul(r, bigMicrosPerUSD)
	sign := scaled.Sign()
	numAbs := new(big.Int).Abs(scaled.Num())
	den := scaled.Denom()

	q, rem := new(big.Int).QuoRem(numAbs, den, new(big.Int))
	// Half-Away-From-Zero: round away from zero when 2*rem >= den.
	twiceRem := new(big.Int).Lsh(rem, 1)
	if twiceRem.Cmp(den) >= 0 {
		q.Add(q, bigOne)
	}
	if sign < 0 {
		q.Neg(q)
	}
	if !q.IsInt64() {
		return 0, fmt.Errorf("%w: %s", ErrMicroUSDOverflow, r.FloatString(6))
	}
	return MicroUSD(q.Int64()), nil
}

// ratToRoundedFloat rounds an exact *big.Rat to decimals decimal places using Half-Away-From-Zero.
func ratToRoundedFloat(r *big.Rat, decimals int) *float64 {
	if r == nil {
		return nil
	}
	if decimals < 0 {
		decimals = 0
	}
	if r.Sign() == 0 {
		v := 0.0
		return &v
	}

	scale := new(big.Int).Exp(bigTen, big.NewInt(int64(decimals)), nil)
	scaled := new(big.Rat).Mul(r, new(big.Rat).SetInt(scale))
	sign := scaled.Sign()
	numAbs := new(big.Int).Abs(scaled.Num())
	den := scaled.Denom()

	q, rem := new(big.Int).QuoRem(numAbs, den, new(big.Int))
	twiceRem := new(big.Int).Lsh(rem, 1)
	if twiceRem.Cmp(den) >= 0 {
		q.Add(q, bigOne)
	}

	if q.Sign() == 0 {
		v := 0.0
		return &v
	}

	// Format exact rounded integer digits with decimal point, then parse to IEEE-754 float64
	// to avoid intermediate division rounding errors.
	digits := q.String()
	var sb strings.Builder
	if sign < 0 {
		sb.WriteByte('-')
	}
	if decimals == 0 {
		sb.WriteString(digits)
	} else if len(digits) <= decimals {
		sb.WriteString("0.")
		for i := 0; i < decimals-len(digits); i++ {
			sb.WriteByte('0')
		}
		sb.WriteString(digits)
	} else {
		split := len(digits) - decimals
		sb.WriteString(digits[:split])
		sb.WriteByte('.')
		sb.WriteString(digits[split:])
	}

	val, err := strconv.ParseFloat(sb.String(), 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		return nil
	}
	if val == 0 {
		val = 0 // normalize -0.0 to 0.0
	}
	return &val
}

// ComputeGrossMargin computes exact actual_cost - account_cost, returning nil if either operand is nil.
func ComputeGrossMargin(actual, account *MicroUSD) *MicroUSD {
	if actual == nil || account == nil {
		return nil
	}
	m := *actual - *account
	return &m
}

// ComputeMarginPct computes (actual_cost - account_cost) / actual_cost * 100 rounded Half-Away-From-Zero to 4dp.
// Returns nil when either input is nil or actual_cost == 0.
func ComputeMarginPct(actual, account *MicroUSD) *float64 {
	if actual == nil || account == nil || *actual == 0 {
		return nil
	}
	num := new(big.Int).Sub(big.NewInt(int64(*actual)), big.NewInt(int64(*account)))
	num.Mul(num, bigHundred)
	den := big.NewInt(int64(*actual))
	return ratToRoundedFloat(new(big.Rat).SetFrac(num, den), 4)
}

// ComputeROIPct computes (actual_cost - account_cost) / account_cost * 100 rounded Half-Away-From-Zero to 4dp.
// Returns nil when either input is nil or account_cost == 0.
func ComputeROIPct(actual, account *MicroUSD) *float64 {
	if actual == nil || account == nil || *account == 0 {
		return nil
	}
	num := new(big.Int).Sub(big.NewInt(int64(*actual)), big.NewInt(int64(*account)))
	num.Mul(num, bigHundred)
	den := big.NewInt(int64(*account))
	return ratToRoundedFloat(new(big.Rat).SetFrac(num, den), 4)
}

// ComputeSharePct computes part / total * 100 rounded Half-Away-From-Zero to 4dp.
// Returns nil when either input is nil or total == 0.
func ComputeSharePct(part, total *MicroUSD) *float64 {
	if part == nil || total == nil || *total == 0 {
		return nil
	}
	num := new(big.Int).Mul(big.NewInt(int64(*part)), bigHundred)
	den := big.NewInt(int64(*total))
	return ratToRoundedFloat(new(big.Rat).SetFrac(num, den), 4)
}

// ParseRateMultiplierFloat parses a PG DECIMAL(10,4)::TEXT rate_multiplier into a 4dp *float64.
func ParseRateMultiplierFloat(raw string) *float64 {
	r, err := ParseDecimalToRat(raw)
	if err != nil {
		return nil
	}
	return ratToRoundedFloat(r, 4)
}

// FormatUSD2 formats a non-negative or signed MicroUSD magnitude to 2 decimal places (Half-Away-From-Zero)
// for human-readable guardrail explanations (e.g., "5.00", "2.45").
func FormatUSD2(m MicroUSD) string {
	neg := m < 0
	var abs uint64
	if neg {
		abs = uint64(-(m + 1)) + 1
	} else {
		abs = uint64(m)
	}
	// 1 cent = 10_000 micros. Half-Away-From-Zero: +5_000 before integer division.
	cents := (abs + 5_000) / 10_000
	dollars := cents / 100
	remCents := cents % 100
	if neg && cents > 0 {
		return fmt.Sprintf("-%d.%02d", dollars, remCents)
	}
	return fmt.Sprintf("%d.%02d", dollars, remCents)
}

// MicroBucketInput represents one unrounded exact USD bucket for Hamilton largest-remainder quantization.
type MicroBucketInput struct {
	Key string   // deterministic ascending tie-break key
	Rat *big.Rat // exact unrounded USD value (nil treated as 0)
}

type hamiltonWorkItem struct {
	origIdx int
	key     string
	base    int64
	rem     *big.Rat // signed fractional remainder in (-1, 1)
}

// QuantizeBucketsToMicroUSD quantizes exact *big.Rat USD buckets into integer MicroUSD values
// whose sum is guaranteed to equal targetTotal with zero micro-dollar drift using Hamilton's
// largest-remainder method and deterministic ascending Key tie-breaking.
func QuantizeBucketsToMicroUSD(targetTotal MicroUSD, buckets []MicroBucketInput) ([]MicroUSD, error) {
	n := len(buckets)
	if n == 0 {
		return []MicroUSD{}, nil
	}

	items := make([]hamiltonWorkItem, n)
	var sumBase int64

	for i, b := range buckets {
		if b.Rat == nil || b.Rat.Sign() == 0 {
			items[i] = hamiltonWorkItem{
				origIdx: i,
				key:     b.Key,
				base:    0,
				rem:     new(big.Rat),
			}
			continue
		}
		scaled := new(big.Rat).Mul(b.Rat, bigMicrosPerUSD)
		// Truncated division toward zero: quo + remNum/den == scaled, with -1 < rem < 1.
		quo, remNum := new(big.Int).QuoRem(scaled.Num(), scaled.Denom(), new(big.Int))
		if !quo.IsInt64() {
			return nil, fmt.Errorf("%w: bucket %q", ErrMicroUSDOverflow, b.Key)
		}
		base := quo.Int64()
		sumBase += base
		items[i] = hamiltonWorkItem{
			origIdx: i,
			key:     b.Key,
			base:    base,
			rem:     new(big.Rat).SetFrac(remNum, scaled.Denom()),
		}
	}

	delta := int64(targetTotal) - sumBase
	if delta != 0 {
		// Safety for any synthetic caller where |delta| >= n: distribute uniform base quota first.
		if delta >= int64(n) || delta <= -int64(n) {
			each := delta / int64(n)
			for i := range items {
				items[i].base += each
			}
			delta -= each * int64(n)
		}
	}

	if delta > 0 {
		sort.Slice(items, func(i, j int) bool {
			cmp := items[i].rem.Cmp(items[j].rem)
			if cmp != 0 {
				return cmp > 0 // largest positive remainder first
			}
			if items[i].key != items[j].key {
				return items[i].key < items[j].key
			}
			return items[i].origIdx < items[j].origIdx
		})
		for i := int64(0); i < delta; i++ {
			items[i].base++
		}
	} else if delta < 0 {
		sort.Slice(items, func(i, j int) bool {
			cmp := items[i].rem.Cmp(items[j].rem)
			if cmp != 0 {
				return cmp < 0 // most negative remainder first
			}
			if items[i].key != items[j].key {
				return items[i].key < items[j].key
			}
			return items[i].origIdx < items[j].origIdx
		})
		need := -delta
		for i := int64(0); i < need; i++ {
			items[i].base--
		}
	}

	out := make([]MicroUSD, n)
	for _, it := range items {
		out[it.origIdx] = MicroUSD(it.base)
	}
	return out, nil
}
