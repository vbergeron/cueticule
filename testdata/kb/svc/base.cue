package kb

import "strings"

// services is grouped by team, then by service name.
services: [string]: [Name=string]: {name: Name}

let defaultTeam = "platform"
team?: string | *defaultTeam
teamLabel: strings.ToUpper(defaultTeam)
