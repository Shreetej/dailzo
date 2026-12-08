package market

import "strings"

// saBanks names Saudi banks by the two-digit bank code an IBAN carries in
// characters 5–6 (SA03 80…: Al Rajhi). Only codes several published lists
// agree on are here; others read as unknown rather than guessed.
var saBanks = map[string]Text{
	"05": {"Alinma Bank", "مصرف الإنماء"},
	"10": {"Saudi National Bank", "البنك الأهلي السعودي"},
	"15": {"Bank Albilad", "بنك البلاد"},
	"20": {"Riyad Bank", "بنك الرياض"},
	"45": {"Saudi Awwal Bank", "البنك السعودي الأول"},
	"55": {"Banque Saudi Fransi", "البنك السعودي الفرنسي"},
	"60": {"Bank AlJazira", "بنك الجزيرة"},
	"80": {"Al Rajhi Bank", "مصرف الراجحي"},
}

// BankName names the bank of a checked IBAN (as Check keeps it: no spaces,
// upper case). ok is false when the bank isn't known.
func BankName(iban string) (Text, bool) {
	if len(iban) < 6 || !strings.HasPrefix(iban, "SA") {
		return Text{}, false
	}
	t, ok := saBanks[iban[4:6]]
	return t, ok
}
