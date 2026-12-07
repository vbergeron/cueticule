package kb

#Workload: {
	name:     string
	replicas: int & >=1
}

#Stateless: {
	#Workload
	replicas: >=2
}

#Stateful: {
	#Workload
	volume: string
}
