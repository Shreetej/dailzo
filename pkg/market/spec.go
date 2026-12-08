package market

// What the partner app needs to draw the joining steps for one kind of
// partner, in one language. Option lists (cuisines, store types, ...) are
// added by the caller from the country's option lists.

type SpecField struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Hint     string `json:"hint,omitempty"`
	Required bool   `json:"required"`
}

type SpecDoc struct {
	Code       string     `json:"code"`
	Title      string     `json:"title"`
	Seen       string     `json:"seen"` // its name for a reviewer
	Note       string     `json:"note,omitempty"`
	File       string     `json:"file"`
	Number     *SpecField `json:"number,omitempty"`
	NumberFrom string     `json:"number_from,omitempty"`
	Expiry     bool       `json:"expiry"`
	Toggle     *SpecField `json:"toggle,omitempty"`
}

type SpecOption struct {
	Code string  `json:"code"`
	Name string  `json:"name"`
	Lat  float64 `json:"lat,omitempty"` // a city's centre
	Lng  float64 `json:"lng,omitempty"`
}

type Spec struct {
	Country     string                  `json:"country"`
	CountryName string                  `json:"country_name"`
	Currency    string                  `json:"currency"`
	PhonePrefix string                  `json:"phone_prefix"`
	Mobile      SpecField               `json:"mobile"`
	OrderPhone  SpecField               `json:"order_phone"`
	ID          SpecField               `json:"id"`
	Plate       SpecField               `json:"plate"`
	Cities      []SpecOption            `json:"cities"`
	Address     []SpecField             `json:"address"`
	Docs        []SpecDoc               `json:"docs"`
	IBAN        SpecField               `json:"iban"`
	IBANLetter  *SpecDoc                `json:"iban_letter,omitempty"`
	Options     map[string][]SpecOption `json:"options"`
}

func specField(f Field, lang string) SpecField {
	return SpecField{Key: f.Key, Label: f.Label.In(lang), Hint: f.Hint.In(lang), Required: f.Required}
}

func specDoc(d Doc, lang string) SpecDoc {
	out := SpecDoc{Code: d.Code, Title: d.Title.In(lang), Seen: d.Title.In(lang), Note: d.Note.In(lang),
		File: d.File.In(lang), NumberFrom: d.NumberFrom, Expiry: d.Expiry}
	if d.Seen.En != "" {
		out.Seen = d.Seen.In(lang)
	}
	if d.Number != nil {
		f := specField(*d.Number, lang)
		out.Number = &f
	}
	if d.Toggle != nil {
		f := specField(*d.Toggle, lang)
		out.Toggle = &f
	}
	return out
}

// Spec describes this country's joining steps for role, in lang.
func (c *Country) Spec(role, lang string) Spec {
	s := Spec{
		Country: c.Code, CountryName: c.Name.In(lang), Currency: c.Currency, PhonePrefix: c.PhonePrefix,
		Mobile: specField(c.Mobile, lang), OrderPhone: specField(c.OrderPhone, lang),
		ID: specField(c.ID, lang), Plate: specField(c.Plate, lang), IBAN: specField(c.IBAN, lang),
		Cities: []SpecOption{}, Address: []SpecField{}, Docs: []SpecDoc{}, Options: map[string][]SpecOption{},
	}
	for _, o := range c.Cities {
		s.Cities = append(s.Cities, SpecOption{Code: o.Code, Name: o.Name.In(lang), Lat: o.Lat, Lng: o.Lng})
	}
	for _, f := range c.Address {
		s.Address = append(s.Address, specField(f, lang))
	}
	for _, d := range c.DocsFor(role) {
		s.Docs = append(s.Docs, specDoc(d, lang))
	}
	if c.PaidByTrdin[role] {
		d := specDoc(c.IBANLetter, lang)
		s.IBANLetter = &d
	}
	return s
}

// OptionKinds are the option lists each kind of partner picks from.
var OptionKinds = map[string][]string{
	"restaurant":       {"cuisine", "prep_time"},
	"grocery":          {"store_type", "store_size", "service_area"},
	"delivery_partner": {"vehicle"},
	"delivery_vendor":  {},
}
