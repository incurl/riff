package nicknames

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/incurl/riff/pb/flarum/domain"
)

// The driver's SANITISATION.
//
// Upstream's `NicknameDriver` does two things to the name it derives,
// and both are about EMAIL:
//
//   - the characters a Markdown or HTML link is written with are
//     stripped, because an email client may render a display name as a
//     hyperlink around them;
//   - a dot is followed by a ZERO-WIDTH SPACE, so an email client does
//     not auto-link a dotted string as a domain name.
//
// The first covers the nicknames stored BEFORE the save-time validation
// rule existed, which is why upstream applies it to the derived name
// rather than only on write.
func TestNicknames_TheDriverSanitisesTheName(t *testing.T) {
	tests := []struct {
		name     string
		nickname string
		want     string
	}{
		{
			name:     "the link syntax is stripped",
			nickname: "Ada [Admin]",
			want:     "Ada Admin",
		},
		{
			name:     "the angle brackets are stripped",
			nickname: "<Ada>",
			want:     "Ada",
		},
		{
			name:     "the parentheses are stripped",
			nickname: "Ada (she/her)",
			want:     "Ada she/her",
		},
		{
			// Upstream's `str_replace('.', ".\u{200B}", …)` replaces
			// the DOT with a dot AND the space — so the space lands
			// AFTER the dot, and the domain's TLD is what an email
			// client would not auto-link.
			name:     "a dot is followed by a zero-width space",
			nickname: "nasty.com",
			want:     "nasty.\u200Bcom",
		},
		{
			name:     "the username falls back when there is no nickname",
			nickname: "",
			want:     "handle",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			user := &domain.User{DisplayName: test.nickname}

			got := displayName(user, "handle")

			assert.Equal(t, test.want, got)
		})
	}
}

// The name is the NICKNAME, and the username is the fallback.
//
// Upstream's driver is `$user->nickname ?: $user->username`.
func TestNicknames_TheDriverPrefersTheNickname(t *testing.T) {
	user := &domain.User{DisplayName: "Ada Lovelace"}

	assert.Equal(t, "Ada Lovelace", displayName(user, "adal"))
}

// The zero-width space is U+200B, not a space and not a soft hyphen.
//
// A space would be VISIBLE — the name would read "nasty .com" — and a
// soft hyphen is rendered by some clients.
func TestNicknames_TheZeroWidthSpaceIsU200B(t *testing.T) {
	user := &domain.User{DisplayName: "nasty.com"}

	got := displayName(user, "handle")

	assert.True(t, strings.ContainsRune(got, '\u200B'), "the name must carry U+200B")
	assert.False(t, strings.Contains(got, " "), "the name must not carry a visible space")
}
