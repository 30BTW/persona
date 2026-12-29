// Package migrate plans, persists, executes and reverses an assistant-computer migration. It coordinates the
// existing settings, conversation-switch, schedule, Inbox execution and node-file primitives through narrow ports;
// it owns no hub routes and adds no field to the assistant root Service.
//
//persona:layer application
package migrate
