package parityfixture

// The order in which the messages a page's Cmds produce reach its update.
// Each Cmd hands its message back after every effect running with it has
// started, in the order the effects ran, which is the phone's order, where
// each reply is a task queued on the main actor. `Cmd.batch [ Cmd.perform A
// t, Cmd.perform B t ]` delivers A and then B, and a Cmd that A's update
// returns lands after B.
//
// Elm 0.19.1 waits the same way and lines up later updates' Cmds the same
// way, but within one batch it does not keep the written order: its Task
// effect manager gets a batch's Cmds last first (_Platform_insert conses),
// and each manager takes its own kind in a turn of its own. Run as a
// Platform.worker with elm/core 1.0.5 and elm/random 1.0.0, the three cases
// below log "BAC", "bac" and "231654" there. Cmd.batch promises no order;
// Mar keeps the written one.
//
// internal/jsserve holds the browser to CmdOrderCases through the real page
// runtime, and internal/iosbundle holds the phone's builtins and dispatcher to
// them through the Swift core.

// CmdOrderSource is a frontend app with one page. Its model is a log that
// update appends one mark to per message it takes; the messages that start a
// case clear the log and return the batch under test.
const CmdOrderSource = `module Main exposing (main)


import UI exposing (vstack, text, button)


type Msg
    = Start
    | StartRandom
    | Mixed
    | A Int
    | B Int
    | C Int
    | RA Int
    | RB Int
    | RC Int
    | M1 Int
    | M2 Int
    | M3 Int
    | M4 Int
    | M5 Int
    | M6 Int


ready : Task Int
ready =
    Task.succeed 0


update : Msg -> String -> ( String, Cmd Msg )
update msg log =
    case msg of
        Start ->
            ( "", Cmd.batch [ Cmd.perform A ready, Cmd.perform B ready ] )

        StartRandom ->
            ( "", Cmd.batch [ Random.generate RA (Random.int 1 6), Random.generate RB (Random.int 1 6) ] )

        Mixed ->
            ( "", Cmd.batch [ Cmd.perform M1 ready, Cmd.batch [ Random.generate M2 (Random.int 1 6), Cmd.perform M3 ready ] ] )

        A _ ->
            ( log ++ "A", Cmd.perform C ready )

        B _ ->
            ( log ++ "B", Cmd.none )

        C _ ->
            ( log ++ "C", Cmd.none )

        RA _ ->
            ( log ++ "a", Random.generate RC (Random.int 1 6) )

        RB _ ->
            ( log ++ "b", Cmd.none )

        RC _ ->
            ( log ++ "c", Cmd.none )

        M1 _ ->
            ( log ++ "1", Cmd.batch [ Cmd.perform M4 ready, Cmd.perform M5 ready ] )

        M2 _ ->
            ( log ++ "2", Cmd.none )

        M3 _ ->
            ( log ++ "3", Cmd.perform M6 ready )

        M4 _ ->
            ( log ++ "4", Cmd.none )

        M5 _ ->
            ( log ++ "5", Cmd.none )

        M6 _ ->
            ( log ++ "6", Cmd.none )


view : String -> View Msg
view log =
    vstack []
        [ button [] Start "start"
        , button [] StartRandom "random"
        , button [] Mixed "mixed"
        , text [] ("LOG[" ++ log ++ "]")
        ]


page : Page
page =
    Page.create
        { path = "/"
        , title = "Order"
        , init = ( "", Cmd.none )
        , update = update
        , view = view
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ page ]
`

// CmdOrderCase is one message sent to CmdOrderSource's page, and the log its
// update leaves once every message the batch produces has been taken.
type CmdOrderCase struct {
	// Msg is the constructor sent; Button is the label of the button on the
	// page that sends it.
	Msg, Button string
	Log         string
	Why         string
}

// CmdOrderCases are the orders both clients are held to.
var CmdOrderCases = []CmdOrderCase{
	{Msg: "Start", Button: "start", Log: "ABC",
		Why: "A and B are delivered in batch order, and the C that A's update returns comes after B"},
	{Msg: "StartRandom", Button: "random", Log: "abc",
		Why: "Random.generate waits its turn the same way"},
	{Msg: "Mixed", Button: "mixed", Log: "123456",
		Why: "a nested batch is delivered in the order its effects ran, and what each update returns joins the end of the line"},
}
