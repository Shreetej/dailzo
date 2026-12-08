// Package market holds what differs from one country to another when a
// partner joins Trdin: the phone and ID formats, the address, the business
// documents each kind of partner must give, and the bank details. The
// partner app draws its joining steps from this, and the server checks every
// answer against it, so a new country is one more entry in countries.
package market

import (
	"os"
	"strings"
	"sync"
)

// Text is one piece of wording in each language the apps speak.
type Text struct {
	En string `json:"en"`
	Ar string `json:"ar"`
}

// In picks the wording for lang, falling back to English.
func (t Text) In(lang string) string {
	if lang == "ar" && t.Ar != "" {
		return t.Ar
	}
	return t.En
}

// Field is one answer a partner types.
type Field struct {
	Key      string
	Label    Text
	Hint     Text
	Required bool
	Format   string // one of the checks in format.go; "" for plain text
}

// Doc is one document a partner must give: usually a number and a photo or
// PDF of it, sometimes a date it runs out.
type Doc struct {
	Code  string
	Title Text // the section title, e.g. "Commercial Registration (CR)"
	// Seen is its name for whoever reviews it (a fleet or Trdin) when
	// Title is written to the partner, e.g. "Your ID". Empty means Title.
	Seen Text
	Note Text // what it is and where to get it
	File Text // what to photograph
	// Number is the document's number, typed in. Nil when the document has
	// none of its own, or when NumberFrom names the answer it comes from.
	Number     *Field
	NumberFrom string
	// Expiry asks for the date it runs out, which must be after today.
	Expiry bool
	// Toggle makes the document optional: when the partner turns it off
	// (e.g. not registered for VAT) nothing else is asked for it.
	Toggle *Field
}

// Option is one choice in a list, e.g. a city.
type Option struct {
	Code string
	Name Text
	// Lat and Lng are a city's centre, where the joining map starts when
	// the phone's location is off. Zero for other choices.
	Lat, Lng float64
}

// Country is everything the joining steps need for one country.
type Country struct {
	Code        string
	Name        Text
	Currency    string
	PhonePrefix string
	Mobile      Field // the partner's own mobile
	OrderPhone  Field // the store's phone for orders, landline allowed
	ID          Field // national ID or residence number
	Plate       Field // a vehicle's number plate
	Cities      []Option
	Address     []Field
	// Docs lists, by kind of partner, the documents asked for.
	Docs map[string][]Doc
	IBAN Field
	// IBANLetter is the bank's letter showing the IBAN and the account's
	// name, asked of the partners Trdin pays directly.
	IBANLetter Doc
	// PaidByTrdin are the kinds of partner Trdin pays, who must send the
	// bank letter. Riders are paid by their fleet.
	PaidByTrdin map[string]bool
}

// Roles are the kinds of partner who join through the steps.
var Roles = map[string]bool{"restaurant": true, "grocery": true, "delivery_partner": true, "delivery_vendor": true}

var countries = map[string]*Country{"SA": saudiArabia()}

var (
	liveOnce sync.Once
	live     *Country
)

// Live is the country Trdin runs in now, from MARKET_COUNTRY (default SA).
// An unknown code falls back to Saudi Arabia rather than leave partners
// with no steps at all.
func Live() *Country {
	liveOnce.Do(func() {
		code := strings.ToUpper(strings.TrimSpace(os.Getenv("MARKET_COUNTRY")))
		if c, ok := countries[code]; ok {
			live = c
			return
		}
		live = countries["SA"]
	})
	return live
}

// Get returns a country by code.
func Get(code string) (*Country, bool) {
	c, ok := countries[strings.ToUpper(code)]
	return c, ok
}

// DocsFor lists the documents a kind of partner gives in this country.
func (c *Country) DocsFor(role string) []Doc {
	return c.Docs[role]
}

// City finds a city by code.
func (c *Country) City(code string) (Option, bool) {
	for _, o := range c.Cities {
		if o.Code == code {
			return o, true
		}
	}
	return Option{}, false
}

func saudiArabia() *Country {
	cr := Doc{
		Code:  "cr",
		Title: Text{"Commercial Registration (CR)", "السجل التجاري"},
		File:  Text{"CR certificate", "شهادة السجل التجاري"},
		Number: &Field{Key: "number", Required: true, Format: "sa_cr",
			Label: Text{"CR number", "رقم السجل التجاري"},
			Hint:  Text{"10 digits", "10 أرقام"}},
	}
	vat := Doc{
		Code:  "vat",
		Title: Text{"VAT", "ضريبة القيمة المضافة"},
		File:  Text{"VAT certificate", "شهادة التسجيل في ضريبة القيمة المضافة"},
		Number: &Field{Key: "number", Required: true, Format: "sa_vat",
			Label: Text{"VAT number", "الرقم الضريبي"},
			Hint:  Text{"15 digits, starts and ends with 3", "15 رقمًا، يبدأ وينتهي بالرقم 3"}},
		Toggle: &Field{Key: "registered",
			Label: Text{"Registered for VAT", "مسجّل في ضريبة القيمة المضافة"},
			Hint: Text{"Turn off if your sales are under the VAT limit and you have no VAT number.",
				"أوقفه إذا كانت مبيعاتك أقل من حد التسجيل وليس لديك رقم ضريبي."}},
	}
	balady := Doc{
		Code:  "balady",
		Title: Text{"Balady licence", "رخصة بلدي"},
		Note: Text{"Your municipality licence for this shop, from the Balady app or website.",
			"رخصة البلدية لهذا المحل، من تطبيق أو موقع بلدي."},
		File: Text{"Balady licence", "رخصة بلدي"},
		Number: &Field{Key: "number", Required: true, Format: "licence",
			Label: Text{"Licence number", "رقم الرخصة"}},
		Expiry: true,
	}
	ownerID := Doc{
		Code:       "owner_id",
		Title:      Text{"Your ID", "هويتك"},
		Seen:       Text{"ID or Iqama", "الهوية أو الإقامة"},
		File:       Text{"National ID or Iqama, front side", "الهوية الوطنية أو الإقامة، الوجه الأمامي"},
		NumberFrom: "id_number",
	}
	licence := Doc{
		Code:  "driving_licence",
		Title: Text{"Driving licence", "رخصة القيادة"},
		File:  Text{"Driving licence, front side", "رخصة القيادة، الوجه الأمامي"},
		Number: &Field{Key: "number", Required: true, Format: "sa_licence",
			Label: Text{"Licence number", "رقم الرخصة"},
			Hint:  Text{"10 digits, the same as your ID or Iqama", "10 أرقام، وهو نفسه رقم هويتك أو إقامتك"}},
		Expiry: true,
	}
	istimara := Doc{
		Code:   "istimara",
		Title:  Text{"Vehicle registration (Istimara)", "رخصة سير المركبة (الاستمارة)"},
		File:   Text{"Vehicle registration (Istimara)", "رخصة سير المركبة (الاستمارة)"},
		Expiry: true,
	}
	return &Country{
		Code:        "SA",
		Name:        Text{"Saudi Arabia", "المملكة العربية السعودية"},
		Currency:    "SAR",
		PhonePrefix: "+966",
		Mobile: Field{Key: "mobile", Required: true, Format: "sa_mobile",
			Label: Text{"Mobile", "رقم الجوال"},
			Hint:  Text{"9 digits, starting with 5", "9 أرقام تبدأ بالرقم 5"}},
		OrderPhone: Field{Key: "order_phone", Required: true, Format: "sa_phone",
			Label: Text{"Phone for orders", "هاتف الطلبات"},
			Hint: Text{"Customers and riders call this if there's a problem with an order.",
				"يتصل به العملاء والمندوبون إذا كانت هناك مشكلة في الطلب."}},
		ID: Field{Key: "id_number", Required: true, Format: "sa_id",
			Label: Text{"National ID or Iqama number", "رقم الهوية الوطنية أو الإقامة"},
			Hint:  Text{"10 digits. Saudi ID starts with 1, Iqama with 2.", "10 أرقام. الهوية الوطنية تبدأ بـ 1، والإقامة بـ 2."}},
		Plate: Field{Key: "plate_number", Required: true, Format: "sa_plate",
			Label: Text{"Plate number", "رقم اللوحة"},
			Hint:  Text{"As on the plate, e.g. ABC 1234", "كما في اللوحة، مثل أ ب ج 1234"}},
		Cities: []Option{{Code: "riyadh", Name: Text{"Riyadh", "الرياض"}, Lat: 24.7136, Lng: 46.6753}},
		Address: []Field{
			{Key: "short_address", Format: "sa_short_address",
				Label: Text{"Short national address (optional)", "العنوان الوطني المختصر (اختياري)"},
				Hint: Text{"The 8-character code from your Saudi National Address, e.g. RRRD2929. Helps riders find you.",
					"الرمز المكوّن من 8 خانات في عنوانك الوطني، مثل RRRD2929. يساعد المندوبين في الوصول إليك."}},
			{Key: "building_no", Required: true, Format: "sa_building",
				Label: Text{"Building number", "رقم المبنى"},
				Hint:  Text{"4 digits", "4 أرقام"}},
			{Key: "district", Required: true, Format: "place",
				Label: Text{"District", "الحي"}},
			{Key: "street", Required: true, Format: "place",
				Label: Text{"Street", "الشارع"}},
		},
		Docs: map[string][]Doc{
			"restaurant":       {cr, vat, balady, ownerID},
			"grocery":          {cr, vat, balady, ownerID},
			"delivery_vendor":  {cr, vat, ownerID},
			"delivery_partner": {istimara, licence, ownerID},
		},
		IBAN: Field{Key: "iban", Required: true, Format: "sa_iban",
			Label: Text{"IBAN", "رقم الآيبان"},
			Hint:  Text{"24 characters, starting with SA", "24 خانة تبدأ بـ SA"}},
		IBANLetter: Doc{
			Code:  "iban_letter",
			Title: Text{"Bank letter", "خطاب البنك"},
			File:  Text{"IBAN letter from your bank", "خطاب الآيبان من البنك"},
			Note: Text{"A letter or a screenshot from your bank app showing the IBAN and the account name.",
				"خطاب أو صورة من تطبيق البنك تظهر رقم الآيبان واسم صاحب الحساب."},
		},
		PaidByTrdin: map[string]bool{"restaurant": true, "grocery": true, "delivery_vendor": true},
	}
}

// SeenTitle is a document's name in lang for whoever reviews it, found by
// its code; ok is false for a code this country doesn't ask for.
func (c *Country) SeenTitle(code, lang string) (title string, ok bool) {
	seen := func(d Doc) string {
		if d.Seen.En != "" {
			return d.Seen.In(lang)
		}
		return d.Title.In(lang)
	}
	if c.IBANLetter.Code == code {
		return seen(c.IBANLetter), true
	}
	for _, docs := range c.Docs {
		for _, d := range docs {
			if d.Code == code {
				return seen(d), true
			}
		}
	}
	return "", false
}
