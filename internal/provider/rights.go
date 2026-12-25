package provider

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Rights is the outcome of checking an item's rights metadata.
type Rights struct {
	Eligible bool
	Label    string
	Reason   string
	// LicenseURL and Statement are the evidence as given by the source.
	LicenseURL string
	Statement  string
	// Caution is an extra warning about a claim that deserves scrutiny.
	Caution string
}

// Blocked returns r made ineligible, keeping its evidence.
func (r Rights) Blocked(label, reason string) Rights {
	return Rights{Label: label, Reason: reason, LicenseURL: r.LicenseURL, Statement: r.Statement}
}

// US works published from 1964 on had their copyright renewed automatically.
const firstAutoRenewedYear = 1964

var (
	ccPublicDomain = regexp.MustCompile(`^/(?:publicdomain/(zero|mark)/1\.0|licenses/publicdomain)/?(?:deed(?:\.[a-zA-Z_-]{2,7})?|legalcode)?$`)
	ccAttribution  = regexp.MustCompile(`^/licenses/(by|by-sa)/(1\.0|2\.0|2\.5|3\.0|4\.0)(?:/[a-z]{2,5})?/?(?:deed(?:\.[a-zA-Z_-]{2,7})?|legalcode)?$`)
	musicWords     = regexp.MustCompile(`(?i)\b(music|songs?|albums?|soundtracks?|concerts?|symphon(y|ies)|jazz|hip[- ]?hop|rock and roll|operas?)\b`)
)

// Phrases that contradict an open license.
var contradictions = []string{
	"all rights reserved", "in copyright", "under copyright", "not in public domain", "not in the public domain",
	"noncommercial", "non-commercial", "no derivatives", "noderivatives", "no-derivatives",
	"streaming only", "stream only", "not for download", "do not download", "do not redistribute",
	"personal use only", "educational use only", "educational purposes only", "used with permission",
}

// AssessLicense applies the approved-license list. Missing, unknown and
// contradictory evidence all make an item ineligible.
func AssessLicense(licenseURLs, statements []string, year int) Rights {
	r := Rights{Statement: strings.Join(statements, "\n")}
	if len(licenseURLs) == 0 {
		return r.Blocked("Rights unknown", "The source gives no license for this item.")
	}
	r.LicenseURL = licenseURLs[0]
	label := RecognizeLicense(licenseURLs[0])
	for _, u := range licenseURLs {
		switch RecognizeLicense(u) {
		case "":
			r.LicenseURL = u
			return r.Blocked("Not permitted", "The license is not on the approved list.")
		case label:
		default:
			return r.Blocked("Conflicting rights", "The source lists more than one license.")
		}
	}
	if phrase := Contradiction(r.Statement); phrase != "" {
		return r.Blocked("Conflicting rights", fmt.Sprintf("The rights text says %q, which contradicts the license.", phrase))
	}

	r.Eligible = true
	r.Label = label
	r.Reason = "Labelled with an approved license. The label came with the item and has not been verified."
	if !strings.HasPrefix(label, "CC BY") && year >= firstAutoRenewedYear {
		r.Caution = fmt.Sprintf("Dated %d. Few works this recent are in the public domain, so check this claim carefully.", year)
	}
	return r
}

// Contradiction returns a phrase in statement that rules out downloading, or "".
func Contradiction(statement string) string {
	lower := strings.ToLower(statement)
	for _, phrase := range contradictions {
		if strings.Contains(lower, phrase) {
			return phrase
		}
	}
	return ""
}

// RecognizeLicense returns the display name of an approved license, or "" if
// raw is not exactly one of them. Look-alike addresses are not accepted.
func RecognizeLicense(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		!slices.Contains([]string{"creativecommons.org", "www.creativecommons.org"}, u.Host) {
		return ""
	}
	if m := ccPublicDomain.FindStringSubmatch(u.Path); m != nil {
		if m[1] == "zero" {
			return "CC0 (claimed)"
		}
		return "Public domain (claimed)"
	}
	if m := ccAttribution.FindStringSubmatch(u.Path); m != nil {
		return "CC " + strings.ToUpper(m[1]) + " " + m[2]
	}
	return ""
}

// IsMusic reports whether subject tags suggest music. Music needs cleared
// rights for both composition and recording, which sources do not state.
func IsMusic(subjects []string) bool {
	return slices.ContainsFunc(subjects, musicWords.MatchString)
}

// MusicBlocked explains why music cannot be downloaded.
func MusicBlocked(r Rights) Rights {
	return r.Blocked("Music not supported", "Music needs clear rights for both the composition and the recording, which cannot be confirmed here.")
}
