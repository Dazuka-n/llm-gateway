# Grafana

`make dev` with the observability profile brings up Prometheus + Grafana with the
dashboard in `dashboards/llm-gateway.json` auto-provisioned:

```sh
docker compose -f infra/docker/compose.yml --profile observability up --build
```

Grafana: http://localhost:3000 (anonymous admin). Prometheus: http://localhost:9090.

## Screenshot for the README

Run `make load`, wait for the 2-minute run to finish, then screenshot the dashboard
(time range "Last 5 minutes") and save it as:

```
docs/img/grafana-load.png
```

The README embeds that path. Keep it under ~500 KB (PNG, 1600px wide is plenty).
