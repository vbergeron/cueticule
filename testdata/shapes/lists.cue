package shapes

#Route: {path: string, to: string}

// A list typed by its elements.
routes: [...#Route]
routes: [{path: "/", to: "web"}, {path: "/api", to: "api"}]

// A list of structs with no element type.
admins: [{name: "ann", level: 1}, {name: "bob", level: 2, oncall: true}]

// A list of lists.
matrix: [[{x: 1}], [{x: 2}, {x: 3}]]

// A list of scalars keeps its value on one line.
tags: ["a", "b", "c"]

// Lists in a pattern merge across all the fields.
teams: [string]: members: [...{name: string}]
teams: core: members: [{name: "ann"}, {name: "bob"}]
teams: edge: members: [{name: "cy"}]
