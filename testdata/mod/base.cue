package kb

import "example.com/kb/lib"

#Service: {
	name: string
	port: lib.#Port
}

// env is set with a tag: cueticule index -t env=prod
env: *"dev" | "prod" @tag(env)
