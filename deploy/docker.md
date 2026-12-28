# Deploy

Deployed by [rpi-services](https://github.com/PlatanosVerdes/rpi-services) from the image on GHCR,
pinned to the CalVer tag that `release.yml` creates on every push to main.

Entry for its `docker-compose.yml`:

```yaml
  # --- Wallapop catalogue: my listings and messages, from @catapopbot ---
  wallapop-catalogue:
    image: ghcr.io/platanosverdes/wallapop-catalogue:${WALLAPOP_CATALOGUE_VERSION}
    container_name: wallapop-catalogue
    labels:
      prometheus.probe: "http://wallapop-catalogue:8000/healthz"
    restart: unless-stopped
    # Longer than the 35 s the service takes at most to finish what is half done.
    stop_grace_period: 40s
    profiles: [wallapop, all]
    mem_limit: 64m
    memswap_limit: 64m
    dns:
      - 8.8.8.8
      - 1.1.1.1
    networks:
      - media-network
    environment:
      TZ: ${TZ:-Europe/Madrid}
      WALLA_PUSHGATEWAY: http://pushgateway:9091
      # @catapopbot, this service's own bot: nothing else may read its updates.
      WALLA_TELEGRAM_TOKEN: ${TELEGRAM_BOT_CATAPOP}
      WALLA_TELEGRAM_CHAT: ${WALLA_TELEGRAM_CHAT}
      WALLA_ACCOUNTS: ${WALLA_ACCOUNTS:-}
    volumes:
      - ${APP_CONFIG_PATH}/wallapop-catalogue:/data
```

The session is the only manual step, and only when the cookie finally expires:

```bash
docker exec wallapop-catalogue wallapop-catalogue session import --cookie '<the __Secure-next-auth.session-token value>'
docker exec wallapop-catalogue wallapop-catalogue session show
```
