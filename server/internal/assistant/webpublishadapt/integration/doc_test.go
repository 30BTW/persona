// Package integration holds the webpublishadapt tests that import the assistant package. They live here, not in webpublishadapt, so
// building webpublishadapt's own tests does not compile the assistant package a second time: the assistant depends on webpublishadapt,
// and Go recompiles everything that depends on a package whose in-package tests change it.
//
//persona:layer testkit
package integration
