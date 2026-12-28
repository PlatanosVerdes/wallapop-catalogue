# The pass and the session

## The pass

Reads the catalogue with `GET /api/v3/user/items` and reactivates each expired listing with
`PUT /api/v3/items/{id}/reactivate`, once a day, with a random pause between listings. A failed pass
is retried after `WALLA_RETRY_EVERY`, so a session imported by hand works within minutes.

## Session

The session is the browser cookie `__Secure-next-auth.session-token`. The service renews the
5-minute access token from it on its own; the cookie lasts about a month. Copy it from DevTools
(Application → Cookies → es.wallapop.com) and paste it in ⚙️ Cuentas, 🔑 Cambiar sesión, or import it:

```bash
docker exec wallapop-catalogue wallapop-catalogue session import --cookie '<value>'
```

The import renews once before storing anything, so it doubles as the check and a dead cookie never
replaces a working one. It also refuses a session of another Wallapop user than the one stored:
`--replace` accepts it, unless it is the user of another configured account.
