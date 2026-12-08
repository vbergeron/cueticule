package shapes

#App: {name: string, port: int | *80}

// Typed through a pattern.
apps: [N=string]: #App & {name: N}
apps: web: port: 8080
apps: api: {}

// Two patterns at one level: each field goes to the pattern it matches.
x: [=~"^a"]: {tag: "A"}
x: [=~"^b"]: {tag: "B"}
x: alpha: {}
x: beta: {}

// Similar structs without a pattern are merged.
envs: dev: {region: "eu", size: 1}
envs: staging: {region: "eu", size: 2}
envs: prod: {region: "us", size: 5, backup: true}

// Different structs stay apart.
config: db: {host: "db.local", port: 5432}
config: cache: {ttlSeconds: 60}
config: queue: {url: "amqp://q", durable: true, retries: 3}

#Job: {name: string, schedule: string}

// A disjunction of definitions: each path is the type its value fits.
task: #App | #Job
task: {name: "nightly", schedule: "0 2 * * *"}

// A disjunction through a pattern.
workers: [N=string]: (#App | #Job) & {name: N}
workers: front: port: 8080
workers: backup: schedule: "@daily"
workers: report: schedule: "@weekly"

// A value computed from a pattern's label.
queues: [Q=string]: {id: "queue-\(Q)", dlq: "\(Q).dead"}
queues: orders: {}

// A definition that is a disjunction.
#Any: #App | #Job
jobs: [string]: #Any
jobs: nightly: {name: "n", schedule: "@daily"}
jobs: site: {name: "s", port: 443}
