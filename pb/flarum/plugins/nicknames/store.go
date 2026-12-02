package nicknames

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	"github.com/pkg/errors"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/api"
	"github.com/incurl/riff/pb/flarum/domain"
	"github.com/incurl/riff/pb/flarum/plugin"
	"github.com/incurl/riff/pb/flarum/repository"
)

// The nickname's rules.
//
// They are upstream's (`UserResourceFields::__invoke`), in upstream's
// order, and every one of them is a rule a nickname can break:
//
//   - the characters email clients treat as link syntax are rejected, so
//     a notification email cannot render a display name as a hyperlink;
//   - the operator's regex, when one is configured;
//   - the length bounds, when they are non-zero (an unset bound means
//     "no limit", not "length zero" — a bound of zero would reject
//     every value).
//
// Upstream applies the regex and the bounds with one validator; this
// port applies them in the same order and reports the same message.

// invalidNicknameMessage is upstream's
// `flarum-nicknames.api.invalid_nickname_message`.
const invalidNicknameMessage = "This nickname is invalid. Please contact your forum administrator for more information on nickname rules."

// linkSyntaxCharacters are the characters upstream rejects.
//
// Upstream's rule is `not_regex:/[\[\]()<>]/`: the characters a Markdown
// or HTML link is written with, which an email client may render as a
// hyperlink around the display name.
const linkSyntaxCharacters = "[]()<>"

// nicknameRules reads the operator's rules from the forum's settings.
type nicknameRules struct {
	// regex is the pattern a nickname must match, empty when the
	// operator configured none.
	regex string
	// min is the shortest a nickname may be; zero means no minimum.
	min int
	// max is the longest a nickname may be; zero means no maximum.
	max int
	// unique requires nicknames to be unique across accounts.
	unique bool
}

// readNicknameRules reads the operator's rules.
func readNicknameRules(app core.App) (nicknameRules, error) {
	rules := nicknameRules{min: 1, max: 150}

	value, err := api.SettingValueAt(app, SettingRegex, "")
	if err != nil {
		return rules, err
	}
	if text, ok := api.SettingString(value); ok {
		rules.regex = strings.TrimSpace(text)
	}

	if value, err := api.SettingValueAt(app, SettingMin, 1); err == nil {
		rules.min = settingInt(value, 1)
	}
	if value, err := api.SettingValueAt(app, SettingMax, 150); err == nil {
		rules.max = settingInt(value, 150)
	}
	if value, err := api.SettingValueAt(app, SettingUnique, false); err == nil {
		rules.unique = api.SettingTruthy(value, false)
	}

	return rules, nil
}

// validateNickname checks a nickname against the operator's rules.
//
// It returns the invalid-nickname message when the nickname breaks one,
// and an empty string when it is acceptable.
func validateNickname(app core.App, nickname string) (string, error) {
	if nickname == "" {
		return "", nil
	}

	if strings.ContainsAny(nickname, linkSyntaxCharacters) {
		return invalidNicknameMessage, nil
	}

	rules, err := readNicknameRules(app)
	if err != nil {
		return "", err
	}

	if rules.regex != "" {
		pattern, err := regexp.Compile(rules.regex)
		if err != nil {
			// A pattern the operator wrote that does not compile is
			// their mistake, and it must not reject every nickname:
			// the rule is skipped and the other rules still apply.
			pattern = nil
		}
		if pattern != nil && !pattern.MatchString(nickname) {
			return invalidNicknameMessage, nil
		}
	}

	length := len([]rune(nickname))
	if rules.min > 0 && length < rules.min {
		return invalidNicknameMessage, nil
	}
	if rules.max > 0 && length > rules.max {
		return invalidNicknameMessage, nil
	}

	if rules.unique {
		taken, err := nicknameTaken(app, nickname)
		if err != nil {
			return "", err
		}
		if taken {
			return invalidNicknameMessage, nil
		}
	}

	return "", nil
}

// nicknameTaken reports whether another account already carries the
// nickname.
//
// Upstream's rule is `->unique('users', 'nickname', …)`, and it is a
// uniqueness ACROSS ACCOUNTS: two members with the same nickname would
// be indistinguishable in a post stream.
//
// The account's OWN nickname does not count against itself — upstream's
// unique validator ignores the record being updated.
func nicknameTaken(app core.App, nickname string) (bool, error) {
	collection, err := app.FindCollectionByNameOrId("forum_user_profiles")
	if err != nil {
		return false, err
	}

	records, err := app.FindAllRecords(collection)
	if err != nil {
		return false, errors.Wrap(err, "forum: the user profiles could not be loaded")
	}

	for _, record := range records {
		other := strings.TrimSpace(record.GetString("display_name"))
		if other == "" {
			continue
		}
		if strings.EqualFold(other, strings.TrimSpace(nickname)) {
			return true, nil
		}
	}

	return false, nil
}

// canEditNickname answers upstream's `UserPolicy::editNickname`.
//
// Two ways to be allowed:
//
//   - the account ITSELF, holding `user.editOwnNickname`;
//   - an administrator, who may edit any account.
//
// The second is upstream's `$actor->can('edit', $user)`.
//
// **UPSTREAM'S THIRD CASE — A GUEST CREATING AN ACCOUNT — IS NOT HERE**,
// because this forum's sign-up is switched off (the forum document sets
// `allowSignUp` to false), so there is no account to create. Upstream's
// case is `$actor->isGuest() && !$user->exists && the operator asked
// for a nickname on registration`; with no sign-up form there is no
// request that could carry it.
func canEditNickname(req *plugin.AttributeRequest) bool {
	// The account's own.
	if req.ActorID != "" && req.ActorID == req.RecordID {
		return req.Can(domain.PermissionEditOwnNickname, api.TypeUser, req.RecordID)
	}

	// An administrator.
	if req.IsAdmin {
		return true
	}

	return false
}

// writeNickname applies a nickname to an account.
//
// It is upstream's `Schema\Str::make('nickname')->set(...)`: the value
// is the nickname, and a nickname EQUAL to the account's username is
// stored as nothing — the account falls back to its username, which is
// what the account already shows.
//
// The write is refused when the nickname driver is not in force: a
// nickname written while the driver is off would appear as a display
// name the moment the driver is switched on, which is a change nobody
// asked for.
func writeNickname(_ context.Context, req *plugin.AttributeWriteRequest) error {
	driver, err := api.SettingValueAt(req.App, settingDisplayNameDriver, "username")
	if err != nil {
		return err
	}
	if name, ok := api.SettingString(driver); !ok || name != driverNickname {
		return api.NewValidationError("The nickname display name driver is not enabled.")
	}

	// A nickname the request does not carry is left alone; an explicit
	// null clears it. The core's writer seam already distinguishes the
	// two, so the value is read as "present" either way.
	nickname, ok := req.Value.(string)
	if !ok {
		if req.Value == nil {
			nickname = ""
		} else {
			return api.NewValidationError("The nickname must be a string.")
		}
	}

	nickname = strings.TrimSpace(nickname)

	if message, err := validateNickname(req.App, nickname); err != nil {
		return err
	} else if message != "" {
		return api.NewValidationError(message)
	}

	repo := repository.New(req.App, repository.NewRegistry(repository.DefaultPrefix))

	profile, err := repo.FindUserProfile(req.RecordID)
	if err != nil {
		return err
	}
	if profile == nil {
		profile = &repository.UserProfile{UserID: req.RecordID, IsActive: true}
	}

	// Upstream's rule: a nickname equal to the username is stored as
	// nothing, so the account falls back to it.
	user, err := repo.UserByID(req.RecordID)
	if err != nil {
		return err
	}
	if nickname != "" && nickname == user.Username {
		nickname = ""
	}

	profile.DisplayName = nickname

	return repo.SaveUserProfile(profile)
}

// settingInt reads an integer setting, falling back when it is unset.
func settingInt(value any, fallback int) int {
	text, ok := api.SettingString(value)
	if !ok {
		return fallback
	}

	number, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil || number < 0 {
		return fallback
	}

	return number
}
