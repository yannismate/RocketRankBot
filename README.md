# RocketRankBot
A Twitch bot allowing viewers to fetch the broadcasters Rocket League Rank 
through chat commands in a customizable format.

## Rank lookups

Commander reads Rocket League Garage profiles through one reusable FlareSolverr session.
Run `docker compose up -d flaresolverr` locally, or set `flareSolverr.url`
to an existing instance.