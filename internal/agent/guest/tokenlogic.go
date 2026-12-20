package guest

// tokenElevationTypeLimited is TokenElevationTypeLimited: the filtered token
// that UAC gives an administrator who signed in, which has a full token linked
// to it.
const tokenElevationTypeLimited = 3

// needsLinkedToken says whether a token of this elevation type (Default 1,
// Full 2, Limited 3) is the filtered half of a pair, so that the user's
// terminals and jobs use its linked, elevated half instead.
func needsLinkedToken(elevationType uint32) bool { return elevationType == tokenElevationTypeLimited }
