package nicknames

import (
	"strings"

	"github.com/incurl/riff/pb/flarum/domain"
)

// The display-name driver.
//
// It is upstream `flarum/nicknames`'s `src/NicknameDriver.php`, and it is
// the whole extension: the nickname column, the form and the settings are
// the COLUMN's business, and the DRIVER is what makes it the name the
// forum shows.
//
// Upstream's driver:
//
//	$name = $user->nickname ?: $user->username;
//	$name = str_replace(['[', ']', '(', ')', '<', '>'], '', $name);
//	return str_replace('.', ".\u{200B}", $name);
//
// **THE NICKNAME FALLS BACK TO THE USERNAME.** An account with no
// nickname is shown by its username, exactly as it was before the
// nickname driver was switched on.
//
// **THE LINK-SYNTAX CHARACTERS ARE STRIPPED.** They are the characters a
// Markdown or HTML link is written with, and an email client may render a
// display name as a hyperlink around them — so "Ada [Admin]" would arrive
// as a mailto: or an http: link.
//
// **AND A DOT IS FOLLOWED BY A ZERO-WIDTH SPACE**, so an email client
// does not auto-link a dotted string as a domain name ("nasty.com"). The
// space is invisible in every rendering context, and it is U+200B.
//
// The first strip covers the nicknames stored BEFORE the save-time
// validation rule existed, which is why upstream applies it to the
// derived name rather than only on write.
func displayName(user *domain.User, username string) string {
	name := strings.TrimSpace(user.DisplayName)
	if name == "" {
		name = username
	}

	// The link-syntax characters.
	name = strings.NewReplacer(
		"[", "",
		"]", "",
		"(", "",
		")", "",
		"<", "",
		">", "",
	).Replace(name)

	// The zero-width space after every dot.
	name = strings.ReplaceAll(name, ".", ".\u200B")

	return name
}
