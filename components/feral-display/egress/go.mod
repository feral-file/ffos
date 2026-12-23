module feralfile.local/player/egress

go 1.26

require github.com/feral-file/ffos-user/components/feral-controld v0.0.0

require github.com/mr-tron/base58 v1.1.0 // indirect

replace github.com/feral-file/ffos-user/components/feral-controld => ../../feral-controld
