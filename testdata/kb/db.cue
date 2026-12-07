package kb

#WebApp: {
	#Stateless
	port: int
}

#Database: {
	#Stateful
	port: *5432 | 3306
}

#ReplicatedDB: {
	#Database
	#Stateless
}
