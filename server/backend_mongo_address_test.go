package main

import (
	"strings"
	"testing"
)

func TestShownMongoAddressHoldsNoSecret(t *testing.T) {
	for _, address := range []string{
		"mongodb://root:s3cret@db1,db2:27018/admin?replicaSet=rs0",
		"mongodb://db1/?tls=true&tlsCertificateKeyFile=/etc/db.pem&tlsCertificateKeyFilePassword=s3cret&replicaSet=rs0",
		"mongodb://db1/?sslclientcertificatekeypassword=s3cret;replicaSet=rs0",
		"mongodb+srv://key@db1/?authMechanismProperties=SERVICE_NAME:x,AWS_SESSION_TOKEN:s3cret=&replicaSet=rs0",
	} {
		shown := NewMongoBackend(address, "").RedactedEndpoint()
		if strings.Contains(shown, "s3cret") || !strings.Contains(shown, "db1") || !strings.Contains(shown, "replicaSet=rs0") ||
			strings.Contains(address, "db.pem") && !strings.Contains(shown, "tlsCertificateKeyFile=/etc/db.pem") {
			t.Errorf("%s is shown as %s", address, shown)
		}
	}
}
