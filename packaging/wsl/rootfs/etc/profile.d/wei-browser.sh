# Web pages and folders open on the Windows side: see /usr/lib/wei/open.
# $BROWSER is one command without arguments; a value you have set is kept.
if [ -z "${BROWSER:-}" ] && [ -x /usr/lib/wei/browser ]; then
    BROWSER=/usr/lib/wei/browser
    export BROWSER
fi
