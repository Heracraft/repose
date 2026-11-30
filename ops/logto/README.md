# Logto at accounts.herakraft.co

repose signs people in through the owner's Logto (DECISIONS I-84). The same
tenant serves the recruiting app, Job Alerts, so every setting below either
names no product or belongs to one application (I-340). Admin console:
`https://logto-admin-lehvjtiqbgmf5dsksyjizxxw.unwrap.link/`.

## Applications

| App ID | Type | Name | Used by |
| --- | --- | --- | --- |
| `osfcu4s5rg0p6tn91lpb8` | SPA | `repose` | dashboard (`PUBLIC_LOGTO_APP_ID`) |
| `jccig5bb3i4d78bq4farv` | Native, device flow | `repose` | CLI (`defaultLogtoClientID`, I-99) |
| `ev18qy8l3y8wslzoyxmjt` | Machine-to-machine | `repose api` | api's Management API calls (I-87) |
| `wc2np1n3r9z4acp2wutev` | Traditional | `repose feedback` | Fider board at `repose.fider.io` (I-415, `ops/fider/README.md`) |
| `kcl4gnzsa68ttme40xy9p` | Traditional | `Job Alerts` | recruiting app |

The name is what the verification emails say (`{{application.name}}`), so
renaming an app renames it in every email it causes.

Each repose app has an application sign-in experience (Applications, the
app, Branding): display name `repose`, logo
`https://repose.run/favicon.png` (the mark), dark logo
`https://repose.run/favicon.svg` (the same mark; it takes the light ink
in the dark scheme), terms `https://repose.run/terms`, privacy
`https://repose.run/privacy`, brand colour `#181817`, dark mode on, dark
brand colour `#F4F4F5`, and custom CSS `ops/logto/sign-in-repose.css`
(I-1824). An application's settings replace the tenant's for that app,
which is how the SPA's sign-in button came to be a stock blue `#60A5FA`
(ENG-53). Job Alerts has display name `Job Alerts` and logo
`https://recruiting.herakraft.co/apple-touch-icon.png`, and takes
everything else from the tenant.
The logo is also the mark in the sign-in emails
(`{{application.branding.logoUrl}}`), so it has to be a PNG or JPEG over
https: Gmail shows neither SVG nor `data:` images. `logo-mark.svg` is the
drawing, kept for a larger PNG render.

## Sign-in experience (tenant-wide)

Every setting here reaches Job Alerts too, so none of them names repose
(I-340); repose's own look lives in its applications.

- Sign-in: email with a verification code, or GitHub. Sign-in and
  register on one page.
- Social: automatic account linking on.
- Branding: brand colour `#181817`, dark mode off.
- Custom CSS: `ops/logto/sign-in.css`, pasted whole: the house style both
  products share.
- Unknown-session fallback: still repose's old domain on 2026-11-30
  (I-1156). It names repose on a shared tenant, so moving it to
  `https://repose.run`, or to a page that names neither product, is the
  owner's call.
- Hide Logto branding: off. Turning it on removes the `Powered by Logto`
  footer from both products' pages; it is a tenant field only, so it waits
  for the owner's word.
- MFA: passkey and TOTP offered, never prompted.

## Dark mode and repose's sheet

With dark mode on for an app, Logto sets `data-theme="dark"` on the page
when the visitor's system asks for dark, and `sign-in-repose.css` gives
that theme the dashboard's dark colours. Off, every visitor gets the light
page. The sheet holds the tenant's rules as well as repose's, so the page
is the same whether Logto puts an app's CSS after the tenant's or in its
place.

## Applying it

From this directory, through the Management API, with a token from the `repose api` app in
`$TOKEN` (the console's Applications pages set the same fields). A PUT
replaces the whole record and clears any field it leaves out, so each body
is the saved record with only repose's fields changed.

```
L=https://accounts.herakraft.co
APPS="wc2np1n3r9z4acp2wutev osfcu4s5rg0p6tn91lpb8 jccig5bb3i4d78bq4farv"   # feedback first
JA=kcl4gnzsa68ttme40xy9p
H="Authorization: Bearer $TOKEN"
KEEP='{color, branding, customCss, displayName, termsOfUseUrl, privacyPolicyUrl}'

# 1. Back up: the tenant, each repose app's record, and what each page gets now.
mkdir -p logto-backup && cd logto-backup
curl -sf -H "$H" $L/api/sign-in-exp > tenant.json
for a in $APPS; do curl -s -H "$H" -o app-$a.json -w "$a %{http_code}\n" $L/api/applications/$a/sign-in-experience; done
for a in $APPS $JA; do curl -sf "$L/api/.well-known/sign-in-exp?appId=$a" > page-$a.json; done

# 2. One app first: the full record with repose's fields.
put() {  # app id
  jq --rawfile css ../sign-in-repose.css "(. // {}) | $KEEP + {
    displayName: \"repose\",
    color: {primaryColor: \"#181817\", isDarkModeEnabled: true, darkPrimaryColor: \"#F4F4F5\"},
    branding: ((.branding // {}) + {logoUrl: \"https://repose.run/favicon.png\",
      darkLogoUrl: \"https://repose.run/favicon.svg\", favicon: \"https://repose.run/favicon.png\"}),
    customCss: \$css,
    termsOfUseUrl: \"https://repose.run/terms\", privacyPolicyUrl: \"https://repose.run/privacy\"}" app-$1.json \
  | curl -sf -X PUT -H "$H" -H 'Content-Type: application/json' --data @- $L/api/applications/$1/sign-in-experience >/dev/null
}
put wc2np1n3r9z4acp2wutev

# 3. Check it, and that Job Alerts did not move.
curl -s "$L/api/.well-known/sign-in-exp?appId=wc2np1n3r9z4acp2wutev" | jq '{color, branding, css: (.customCss|length)}'
curl -s "$L/api/.well-known/sign-in-exp?appId=$JA" | jq -S . | diff - <(jq -S . page-$JA.json) && echo "Job Alerts unchanged"
```

What step 3 says about the app's CSS: `css` equal to the length of
`sign-in-repose.css` means the app's CSS replaces the tenant's; equal to
the two sheets together means Logto appends it; equal to `sign-in.css`
alone means this Logto ignores an app's CSS for first-party apps. In the
first two cases go on with the other two apps (`put osfcu4s5rg0p6tn91lpb8;
put jccig5bb3i4d78bq4farv`) and check each page the same way. In the
third, roll back and stop: the dark theme then needs the tenant's sheet,
which reaches Job Alerts, and that is the owner's call.

Rollback, from the backup:

```
for a in $APPS; do
  jq "$KEEP" app-$a.json | curl -sf -X PUT -H "$H" -H 'Content-Type: application/json' --data @- $L/api/applications/$a/sign-in-experience >/dev/null
done
```

An app whose backup was a 404 had no record of its own, and the API has no
delete for one: put the tenant's values back for it (`jq "$KEEP"
tenant.json`), which is what its page showed before.

`node preview.mjs <dir>` loads the live page at 1440 and 390 in both
schemes, as it is and as it will be with these settings, and prints each
one's colours and focus rings; once applied, its before rows read like its
after rows. It shows the page with the footer hidden; `HIDE_LOGTO=0 node
preview.mjs <dir>` shows it with the footer, as it stays until the owner
turns it off.

## Emails

Connector: SMTP (`8y9x2byc8npj`) through Resend, from
`login@accounts.herakraft.co`, replies to `support@herakraft.co`.

The nine templates come from `ops/logto/emails/build.py`:

```
python3 ops/logto/emails/build.py   # writes templates.json and preview/*.html
```

`templates.json` is the connector's `templates` array. Each entry also gets
`"sendFrom": "{{application.name}} <login@accounts.herakraft.co>"` (Generic
and OrganizationInvitation: `Herakraft <login@...>`) when applied; the
console's form doesn't show `sendFrom`, so apply through the Management API
(`PATCH /api/connectors/8y9x2byc8npj` with the whole `config`, the SMTP
password included, read back from a `GET` of the same connector). Open
`preview/SignIn.html` to look at one before applying.

Only `{{code}}`, `{{link}}`, `{{application.name}}` and, in the four
sign-in usage types, `{{application.branding.logoUrl}}` are used: Logto
replaces variables with a regex, has no conditionals, and leaves a variable
whose root is missing in the email as typed.
