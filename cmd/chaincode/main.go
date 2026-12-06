package main

import (
	"fmt"
	"log"
	"os"

	"grad/internal/chaincode"
	"grad/internal/protocol"

	"github.com/hyperledger/fabric-chaincode-go/v2/shim"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	address, id, rootPath := os.Getenv("CHAINCODE_SERVER_ADDRESS"), os.Getenv("CHAINCODE_ID"), os.Getenv("GRAD_ROOT_PATH")
	if address == "" || id == "" || rootPath == "" {
		return fmt.Errorf("CHAINCODE_SERVER_ADDRESS, CHAINCODE_ID and GRAD_ROOT_PATH are required")
	}
	raw, err := os.ReadFile(rootPath)
	if err != nil {
		return err
	}
	var root protocol.Root
	if err := protocol.Decode(raw, &root); err != nil {
		return err
	}
	if !root.ApplicationKey.Valid() || !root.Manager.Valid() || root.Manager.MSP != "TMsp" {
		return fmt.Errorf("invalid pre-provisioned T root")
	}
	server := shim.ChaincodeServer{
		CCID: id, Address: address, CC: chaincode.Registry{Root: root},
		TLSProps: shim.TLSProperties{Disabled: true},
	}
	return server.Start()
}
