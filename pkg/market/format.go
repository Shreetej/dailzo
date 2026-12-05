package market

import (
	"math/big"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Problem explains, in each language, why an answer was refused.
type Problem = Text

var (
	msgRequired = Text{"This is needed.", "هذا الحقل مطلوب."}
	formats     = map[string]func(string) (string, *Problem){
		"sa_mobile":        saMobile,
		"sa_phone":         saPhone,
		"sa_id":            saID,
		"sa_licence":       saLicence,
		"sa_cr":            digitsExactly(10, Text{"A CR number is 10 digits.", "رقم السجل التجاري 10 أرقام."}),
		"sa_vat":           saVAT,
		"sa_iban":          saIBAN,
		"sa_short_address": saShortAddress,
		"sa_building":      digitsExactly(4, Text{"The building number is 4 digits.", "رقم المبنى 4 أرقام."}),
		"sa_plate":         saPlate,
		"licence":          licenceNumber,
		"place":            textBetween(2, 100),
		"name":             personName,
	}
)

// Required is the problem for an answer left empty.
func Required() *Problem { p := msgRequired; return &p }

// Check runs the named check on value and returns the value as it should be
// kept (spaces taken out, the country code put in front of phone numbers)
// or why it was refused. An unknown or empty format only trims the value.
func Check(format, value string) (string, *Problem) {
	value = strings.TrimSpace(value)
	if f, ok := formats[format]; ok {
		return f(value)
	}
	return value, nil
}

// digitsOnly keeps the digits, reading Arabic-Indic digits as 0–9, and
// drops spaces and dashes. ok is false if anything else was typed.
func digitsOnly(s string) (string, bool) {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r >= '٠' && r <= '٩':
			b.WriteRune('0' + (r - '٠'))
		case r == ' ' || r == '-':
		default:
			return "", false
		}
	}
	return b.String(), true
}

func digitsExactly(n int, msg Text) func(string) (string, *Problem) {
	return func(s string) (string, *Problem) {
		d, ok := digitsOnly(s)
		if !ok || len(d) != n {
			return "", &msg
		}
		return d, nil
	}
}

// saNational strips the ways a Saudi number is written before its 9 digits:
// +966, 00966, 966 or a leading 0.
func saNational(s string) (string, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "+")
	d, ok := digitsOnly(s)
	if !ok {
		return "", false
	}
	switch {
	case strings.HasPrefix(d, "00966"):
		d = d[5:]
	case strings.HasPrefix(d, "966") && len(d) == 12:
		d = d[3:]
	case strings.HasPrefix(d, "0") && len(d) == 10:
		d = d[1:]
	}
	return d, len(d) == 9
}

func saMobile(s string) (string, *Problem) {
	d, ok := saNational(s)
	if !ok || d[0] != '5' {
		return "", &Problem{"Enter a Saudi mobile: 9 digits starting with 5.", "أدخل رقم جوال سعودي: 9 أرقام تبدأ بالرقم 5."}
	}
	return "+966" + d, nil
}

// saPhone also takes landlines, whose area codes are 11–17 (e.g. Riyadh 11).
func saPhone(s string) (string, *Problem) {
	d, ok := saNational(s)
	if !ok || !(d[0] == '5' || (d[0] == '1' && d[1] >= '1' && d[1] <= '7')) {
		return "", &Problem{"Enter a Saudi phone: a mobile starting with 5, or a landline with its area code, e.g. 11 for Riyadh.",
			"أدخل رقمًا سعوديًا: جوال يبدأ بـ 5، أو هاتف ثابت مع رمز المنطقة، مثل 11 للرياض."}
	}
	return "+966" + d, nil
}

// luhn reports whether the digits pass the Luhn check, which the last digit
// of a Saudi ID or Iqama number is made with.
func luhn(d string) bool {
	sum := 0
	for i := len(d) - 1; i >= 0; i-- {
		n := int(d[i] - '0')
		if (len(d)-1-i)%2 == 1 {
			n *= 2
			if n > 9 {
				n -= 9
			}
		}
		sum += n
	}
	return sum%10 == 0
}

func saID(s string) (string, *Problem) {
	d, ok := digitsOnly(s)
	if !ok || len(d) != 10 || (d[0] != '1' && d[0] != '2') {
		return "", &Problem{"An ID or Iqama number is 10 digits, starting with 1 or 2.", "رقم الهوية أو الإقامة 10 أرقام يبدأ بـ 1 أو 2."}
	}
	if !luhn(d) {
		return "", &Problem{"This number isn't a valid ID or Iqama. Check it against your card.", "هذا الرقم غير صحيح. طابقه مع بطاقتك."}
	}
	return d, nil
}

// IDKind says whether a valid Saudi number is a citizen's ID or an Iqama.
func IDKind(id string) Text {
	if strings.HasPrefix(id, "2") {
		return Text{"Iqama", "إقامة"}
	}
	return Text{"Saudi national ID", "هوية وطنية"}
}

// A Saudi driving licence carries the holder's ID or Iqama number.
func saLicence(s string) (string, *Problem) {
	d, ok := digitsOnly(s)
	if !ok || len(d) != 10 || (d[0] != '1' && d[0] != '2') {
		return "", &Problem{"A licence number is 10 digits, the same as your ID or Iqama.", "رقم الرخصة 10 أرقام، وهو نفسه رقم الهوية أو الإقامة."}
	}
	return d, nil
}

func saVAT(s string) (string, *Problem) {
	d, ok := digitsOnly(s)
	if !ok || len(d) != 15 || d[0] != '3' || d[14] != '3' {
		return "", &Problem{"A VAT number is 15 digits and starts and ends with 3.", "الرقم الضريبي 15 رقمًا يبدأ وينتهي بالرقم 3."}
	}
	return d, nil
}

// ibanOK checks an IBAN's two check digits (ISO 13616, mod 97).
func ibanOK(iban string) bool {
	moved := iban[4:] + iban[:4]
	var b strings.Builder
	for _, r := range moved {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteString(big.NewInt(int64(r - 'A' + 10)).String())
		default:
			return false
		}
	}
	n, ok := new(big.Int).SetString(b.String(), 10)
	return ok && new(big.Int).Mod(n, big.NewInt(97)).Int64() == 1
}

var saIBANShape = regexp.MustCompile(`^SA\d{2}[0-9A-Z]{20}$`)

func saIBAN(s string) (string, *Problem) {
	v := strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(s))
	if !saIBANShape.MatchString(v) {
		return "", &Problem{"A Saudi IBAN is 24 characters and starts with SA.", "رقم الآيبان السعودي 24 خانة ويبدأ بـ SA."}
	}
	if !ibanOK(v) {
		return "", &Problem{"This IBAN isn't valid. Check it against your bank app.", "رقم الآيبان غير صحيح. طابقه مع تطبيق البنك."}
	}
	return v, nil
}

var shortAddress = regexp.MustCompile(`^[A-Z]{4}[0-9]{4}$`)

func saShortAddress(s string) (string, *Problem) {
	v := strings.ToUpper(strings.ReplaceAll(s, " ", ""))
	if v == "" {
		return "", nil
	}
	if !shortAddress.MatchString(v) {
		return "", &Problem{"A short address is 4 letters then 4 digits, e.g. RRRD2929.", "العنوان المختصر 4 أحرف ثم 4 أرقام، مثل RRRD2929."}
	}
	return v, nil
}

// saPlate takes a Saudi plate: up to 4 digits and up to 3 letters, in
// Arabic or Latin, in either order.
func saPlate(s string) (string, *Problem) {
	digits, letters := 0, 0
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		switch {
		case r >= '0' && r <= '9':
			digits++
			b.WriteRune(r)
		case r >= '٠' && r <= '٩':
			digits++
			b.WriteRune('0' + (r - '٠'))
		case (r >= 'A' && r <= 'Z') || unicode.In(r, unicode.Arabic):
			letters++
			b.WriteRune(r)
		case r == ' ' || r == '-':
			if b.Len() > 0 && !strings.HasSuffix(b.String(), " ") {
				b.WriteRune(' ')
			}
		default:
			digits = -100
		}
	}
	if digits < 1 || digits > 4 || letters < 1 || letters > 3 {
		return "", &Problem{"A plate is up to 4 digits and up to 3 letters, e.g. ABC 1234.", "اللوحة حتى 4 أرقام و3 أحرف، مثل ABC 1234."}
	}
	return strings.TrimSpace(b.String()), nil
}

var licenceShape = regexp.MustCompile(`^[0-9A-Z/-]{4,25}$`)

func licenceNumber(s string) (string, *Problem) {
	v := strings.ToUpper(strings.ReplaceAll(s, " ", ""))
	if d, ok := digitsOnly(v); ok {
		v = d
	}
	if !licenceShape.MatchString(v) {
		return "", &Problem{"Type the licence number as it is on the licence.", "اكتب رقم الرخصة كما هو مكتوب فيها."}
	}
	return v, nil
}

func textBetween(min, max int) func(string) (string, *Problem) {
	return func(s string) (string, *Problem) {
		s = strings.Join(strings.Fields(s), " ")
		if n := len([]rune(s)); n < min || n > max {
			return "", &Problem{"This is too short or too long.", "النص قصير جدًا أو طويل جدًا."}
		}
		return s, nil
	}
}

func personName(s string) (string, *Problem) {
	s = strings.Join(strings.Fields(s), " ")
	n := len([]rune(s))
	letters := 0
	for _, r := range s {
		if unicode.IsLetter(r) {
			letters++
		}
	}
	if n < 3 || n > 100 || letters < 2 || !strings.Contains(s, " ") {
		return "", &Problem{"Write your full name, as on your ID.", "اكتب اسمك الكامل كما في هويتك."}
	}
	return s, nil
}

// Expiry checks a "valid until" date (YYYY-MM-DD) is after today.
func Expiry(value string, today time.Time) (string, *Problem) {
	d, err := time.Parse("2006-01-02", strings.TrimSpace(value))
	if err != nil {
		return "", &Problem{"Pick the date it runs out.", "اختر تاريخ الانتهاء."}
	}
	y, m, dd := today.Date()
	if !d.After(time.Date(y, m, dd, 0, 0, 0, 0, time.UTC)) {
		return "", &Problem{"This has run out. Renew it, then add the new one.", "انتهت صلاحيتها. جدّدها ثم أضف الجديدة."}
	}
	return d.Format("2006-01-02"), nil
}
