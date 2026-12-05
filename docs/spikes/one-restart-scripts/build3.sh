#!/bin/sh
W=/home/drew/repo/mads/.claude/worktrees/agent-a384c4c401b979616
cd $W
rm -rf /tmp/spike1/dist/v9.0.3
cp -r /tmp/spike1/dist/v9.0.2 /tmp/spike1/dist/v9.0.3
for p in mads:cmd/mads router:services/router mesh:services/mesh; do
  n=${p%%:*}; d=${p#*:}
  go build -ldflags "-X github.com/drewkidwell/mads/pkg/buildinfo.version=v9.0.3" -o /tmp/spike1/dist/v9.0.3/bin/$n ./$d
done
printf '{"version":"v9.0.3","dirty":false}\n' > /tmp/spike1/dist/v9.0.3/VERSION.json
rm -f /tmp/spike1/dist/v9.0.3/bin/data
printf '#!/bin/sh\necho "data: boom (spike)" >&2\nexit 1\n' > /tmp/spike1/dist/v9.0.3/bin/data
chmod +x /tmp/spike1/dist/v9.0.3/bin/data
ls /tmp/spike1/dist/v9.0.3/bin
