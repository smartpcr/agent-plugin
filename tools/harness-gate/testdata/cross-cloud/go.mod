module example.com/crosscloud

go 1.27.4

require github.com/aws/fake v0.0.0

replace github.com/aws/fake => ./awsfake
