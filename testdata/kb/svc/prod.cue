package kb

services: pay: db: replicas: >=3
for team, svcs in services for k, v in svcs {
	monitors: "\(team)-\(k)": target: v.name
}
