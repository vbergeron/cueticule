package kb

// The schema, shared by the instances dev and prod.
#Svc: {
	name:     string
	replicas: int & >=1
}

services: [N=string]: #Svc & {name: N}
