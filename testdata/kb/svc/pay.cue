package kb

services: pay: db: #ReplicatedDB & {
	replicas: 3
	volume:   "pay-data"
}
services: pay: web: #WebApp & {port: 8080, replicas: 2}
"x-legacy": true
