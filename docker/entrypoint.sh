#!/bin/sh
# Entrypoint for every role. Checks the required settings, applies pending migrations (safe to run
# from every container at once: applied migrations are skipped and a database lock serialises runs),
# then starts the role.
#   web        nginx and PHP-FPM under supervisord, port 8080
#   worker     the job worker (bin/worker)
#   scheduler  the scheduler (bin/scheduler)
# Any other command is run as given, after the same checks and migration.
set -eu
cd /app

missing=""
for name in DB_HOST DB_NAME DB_USER DB_PASSWORD REDIS_HOST APP_KEY; do
  eval "value=\${$name:-}"
  if [ -z "$value" ]; then missing="$missing $name"; fi
done
if [ -n "$missing" ]; then
  echo "entrypoint: refusing to start, missing setting(s):$missing" >&2
  echo "  Set them in the environment (Coolify: the application's Environment Variables) and redeploy." >&2
  exit 1
fi

php bin/migrate

role="${1:-web}"
case "$role" in
  web)       exec supervisord -c /etc/supervisor/web.conf ;;
  worker)    shift; exec php bin/worker "$@" ;;
  scheduler) shift; exec php bin/scheduler "$@" ;;
  *)         exec "$@" ;;
esac
