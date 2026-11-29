// Package parity holds what the cross-runtime checks share: the Mar
// programs both runtimes run, and the fake browser the web half runs in.
//
// It lives in its own package for a reason that is the whole point of the
// exercise: "the same program behaves the same way on the web and on iOS" is
// only a claim about the same program if both tests literally read the same
// bytes. Two copies of a source string drift, and the drift lands in the one
// place where it is invisible: the tests keep passing while they quietly stop
// comparing anything.
//
// internal/jsserve drives it through runtime.js in a fake browser;
// internal/iosbundle drives it through the Swift runtime on a simulator.
package parity

// NavSource is a three-page app: a counter you can bump, a second page to
// navigate to, and a third that is the same page declared with Page.sheet.
//
// The label in each view makes a screen self-identifying, so a wrong-page
// render fails loudly instead of looking like a wrong counter: the two
// failures have very different causes and an assertion that cannot tell them
// apart is not worth much.
const NavSource = `module Main exposing (main)


import UI exposing (vstack, text, button, navigationStack, navigationTitle)


type alias Model =
    { n : Int }


type Msg
    = Bump


init : (Model, Cmd Msg)
init = ( { n = 0 }, Cmd.none )


update : Msg -> Model -> (Model, Cmd Msg)
update _ model = ( { model | n = model.n + 1 }, Cmd.none )


viewFor : String -> Model -> View Msg
viewFor label model =
    navigationStack [ navigationTitle label ]
        [ vstack []
            [ text [] (label ++ "=" ++ String.fromInt model.n)
            , button [] Bump "bump"
            ]
        ]


pageA : Page
pageA =
    Page.create
        { path = "/a"
        , title = "A"
        , init = init
        , update = update
        , view = viewFor "A"
        , subscriptions = always Sub.none
        }


pageB : Page
pageB =
    Page.create
        { path = "/b"
        , title = "B"
        , init = init
        , update = update
        , view = viewFor "B"
        , subscriptions = always Sub.none
        }


-- Same page in every respect except how it is shown: Page.sheet asks the
-- runtime to lay it OVER the screen it was reached from instead of replacing
-- it. Nothing else about the page changes, which is the claim under test.
pageS : Page
pageS =
    Page.sheet
        (Page.create
            { path = "/s"
            , title = "S"
            , init = init
            , update = update
            , view = viewFor "S"
            , subscriptions = always Sub.none
            }
        )


-- A presented route that NESTS: /a/nested sits under /a in the url, the way
-- a real one does (/classes/3/attendance under /classes/3). Opened cold it
-- has a parent to be presented over; pageS, top-level, has none and falls
-- back to the app's first page. Two fixtures for the two branches.
pageN : Page
pageN =
    Page.sheet
        (Page.create
            { path = "/a/nested"
            , title = "N"
            , init = init
            , update = update
            , view = viewFor "N"
            , subscriptions = always Sub.none
            }
        )


main : Cmd ()
main =
    App.frontend [ pageA, pageB, pageS, pageN ]
`

// UISource puts one of every widget on a single screen, with a counter so that
// pressing the first button changes what is written and the "after one tap"
// half of the comparison means something.
//
// A fixture rather than the 33 examples on purpose: this one runs in a test,
// every time, with no dev server and no network. The examples sweep covers
// breadth once; this covers the primitives forever.
const UISource = `module Main exposing (main)


import UI exposing
    ( navigationStack, navigationTitle, form, section, header, footer
    , vstack, hstack, text, button, textField, errorText, list
    , toggle, spacer, empty, disabled, width, chars
    )


type alias Model =
    { n : Int
    , draft : String
    , on : Bool
    }


type Msg
    = Bump
    | DraftChanged String
    | Toggled Bool


init : (Model, Cmd Msg)
init = ( { n = 0, draft = "typed", on = True }, Cmd.none )


update : Msg -> Model -> (Model, Cmd Msg)
update msg model =
    case msg of
        Bump ->
            ( { model | n = model.n + 1 }, Cmd.none )

        DraftChanged s ->
            ( { model | draft = s }, Cmd.none )

        Toggled b ->
            ( { model | on = b }, Cmd.none )


view : Model -> View Msg
view model =
    navigationStack [ navigationTitle "Surface" ]
        [ form
            [ section [ header "Counter", footer "the model, on screen" ]
                [ text [] ("n=" ++ String.fromInt model.n)
                , hstack [] [ text [] "left", spacer, text [] "right" ]
                , button [] Bump "bump"
                , button [ disabled True ] Bump "inert"
                ]
            , section [ header "Input" ]
                [ textField
                    [ width (chars 20) ]
                    "Label" model.draft DraftChanged
                , toggle [] "Switch" model.on Toggled
                , errorText "a problem"
                , empty
                ]
            , section [ header "List" ]
                [ list [] (List.map row [ 1, 2, 3 ]) ]
            ]
        ]


row : Int -> View Msg
row i =
    vstack [] [ text [] ("row " ++ String.fromInt i) ]


page : Page
page =
    Page.create
        { path = "/"
        , title = "Surface"
        , init = init
        , update = update
        , view = view
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ page ]
`

// CanvasSource is the same idea for the draw list: every Shape builder, both
// colour builders, nested groups, and each transform, all derived from the
// counter so a tap moves the whole scene.
//
// Canvas screens were the blind spot the text comparison could not see: they
// put no words on screen, so both platforms reported an empty string and
// "matched" by having nothing to say. What they DO produce is a list of
// shapes, built by the same Mar code from the same model, so that list, not
// the pixels, is the thing to compare.
const CanvasSource = `module Main exposing (main)


import Canvas exposing (canvas, rect, circle, triangle, group, rgb, rgba)
import UI exposing (navigationStack, navigationTitle, vstack, button, text)


type alias Model =
    { n : Int }


type Msg
    = Bump


init : (Model, Cmd Msg)
init = ( { n = 0 }, Cmd.none )


update : Msg -> Model -> (Model, Cmd Msg)
update _ model = ( { model | n = model.n + 1 }, Cmd.none )


scene : Int -> List Shape
scene n =
    [ rect n (n * 2) 40 30 (rgb 10 20 30)
    , circle (100 - n) 50 (8 + n) (rgba 200 100 50 128)
    , triangle 0 0 (10 + n) 0 5 (20 + n) (rgb 0 0 0)
    , Canvas.text (5 + n) 60 9 Canvas.Left (rgb 255 255 255) ("n=" ++ String.fromInt n)
    , group [ Canvas.Translate n 7, Canvas.Rotate (Math.degrees (n * 15)), Canvas.Scale 2 2 ]
        [ rect 1 2 3 4 (rgb 1 2 3)
        , group [ Canvas.Blend Canvas.Add, Canvas.Alpha 128 ]
            [ circle 0 0 (n + 1) (rgb 9 9 9) ]
        ]
    ]


view : Model -> View Msg
view model =
    navigationStack [ navigationTitle "Shapes" ]
        [ vstack []
            [ text [] ("n=" ++ String.fromInt model.n)
            , button [] Bump "bump"
            , canvas Pixelated [] (scene model.n)
            ]
        ]


page : Page
page =
    Page.create
        { path = "/"
        , title = "Shapes"
        , init = init
        , update = update
        , view = view
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ page ]
`

// BoxSource is a canvas that reports its whole box -- size AND the four
// safe-area insets -- and prints what it last heard. The printed line is the
// only way to see what watchSize delivered, and it counts the messages, so a
// duplicate or a missing one is visible as a number rather than inferred.
//
// The insets are the point: they are what an app has to keep controls out of,
// and the case that breaks them (a 180-degree turn in landscape, which moves
// the notch without changing the size) is invisible in any test that only
// watches the size. See docs/adrs/0034-a-mirror-reports-the-whole-box.md.
const BoxSource = `module Main exposing (main)


import Canvas exposing (canvas, rect, rgb, watchSize)
import UI exposing (navigationStack, navigationTitle, vstack, text)


type alias Box =
    { w : Int, h : Int, top : Int, right : Int, bottom : Int, left : Int }


type alias Model =
    { box : Box, seen : Int }


type Msg
    = Sized Box


init : (Model, Cmd Msg)
init =
    ( { box = { w = 0, h = 0, top = 0, right = 0, bottom = 0, left = 0 }, seen = 0 }
    , Cmd.none
    )


update : Msg -> Model -> (Model, Cmd Msg)
update msg model =
    case msg of
        Sized box ->
            ( { model | box = box, seen = model.seen + 1 }, Cmd.none )


line : Model -> String
line model =
    "box=" ++ String.fromInt model.box.w ++ "x" ++ String.fromInt model.box.h
        ++ " insets=" ++ String.fromInt model.box.top
        ++ "," ++ String.fromInt model.box.right
        ++ "," ++ String.fromInt model.box.bottom
        ++ "," ++ String.fromInt model.box.left
        ++ " seen=" ++ String.fromInt model.seen


view : Model -> View Msg
view model =
    navigationStack [ navigationTitle "Box" ]
        [ vstack []
            [ text [] (line model)
            , canvas Pixelated [ watchSize Sized ] [ rect 0 0 4 4 (rgb 1 2 3) ]
            ]
        ]


page : Page
page =
    Page.create
        { path = "/"
        , title = "Box"
        , init = init
        , update = update
        , view = view
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ page ]
`

// SubsSource is an app whose pages watch the device, to check that a page
// gets the device's state each time it is shown: when it is pushed, when Back
// returns to it, when it replaces another, and when it starts watching while
// a shared store already does.
//
// Each count is the number of Device messages that page received. A page
// shown once, with nothing changing, must read 1: 0 is a page left without
// the state, 2 is a state handed over twice.
//
// N is the landing page and watches nothing, so the first page that watches
// is shown by a navigation. The store's own count is not shown: what is under
// test is what each page receives. (On the web the store watches from the
// first render, so A and B join its running source; on the phone each page
// runtime starts its own. The counts are the same either way.)
const SubsSource = `module Main exposing (main)


import UI exposing (vstack, text, button, navigationStack, navigationTitle)


type StoreMsg
    = StoreGot Device


store : App.Shared Int StoreMsg
store =
    App.shared
        { init = ( 0, Cmd.none )
        , update = \_ n -> ( n + 1, Cmd.none )
        , subscriptions = \_ -> Device.watch StoreGot
        }


type alias Model =
    { n : Int, armed : Bool }


type Msg
    = Arm
    | Got Device


init : (Model, Cmd Msg)
init = ( { n = 0, armed = False }, Cmd.none )


update : Msg -> Model -> (Model, Cmd Msg)
update msg model =
    case msg of
        Arm -> ( { model | armed = True }, Cmd.none )
        Got _ -> ( { model | n = model.n + 1 }, Cmd.none )


viewFor : String -> Model -> View Msg
viewFor label model =
    navigationStack [ navigationTitle label ]
        [ vstack []
            [ text [] (label ++ "=" ++ String.fromInt model.n)
            , button [] Arm "arm"
            ]
        ]


page : String -> String -> (Model -> Sub Msg) -> Page
page path label subs =
    Page.create
        { path = path
        , title = label
        , init = init
        , update = update
        , view = viewFor label
        , subscriptions = subs
        }


watchingAlways : Model -> Sub Msg
watchingAlways _ =
    Device.watch Got


-- L starts watching only when "arm" is pressed, while the store it reads
-- has been watching all along: it joins a source that is already running.
watchingOnceArmed : Model -> Sub Msg
watchingOnceArmed model =
    if model.armed then Device.watch Got else Sub.none


-- K arms itself in init: it starts watching in the same turn as the store's
-- source starts, and is handed the state once.
armAtOnce : (Model, Cmd Msg)
armAtOnce =
    ( { n = 0, armed = False }, Cmd.perform (\_ -> Arm) Time.now )


pageN : Page
pageN =
    page "/" "N" (always Sub.none)


pageA : Page
pageA =
    page "/a" "A" watchingAlways


pageB : Page
pageB =
    page "/b" "B" watchingAlways


pageP : Page
pageP =
    Page.withShared store (\_ -> page "/p" "P" (always Sub.none))


pageL : Page
pageL =
    Page.withShared store (\_ -> page "/l" "L" watchingOnceArmed)


pageK : Page
pageK =
    Page.withShared store
        (\_ ->
            Page.create
                { path = "/k"
                , title = "K"
                , init = armAtOnce
                , update = update
                , view = viewFor "K"
                , subscriptions = watchingOnceArmed
                }
        )


main : Cmd ()
main =
    App.frontend [ pageN, pageA, pageB, pageP, pageL, pageK ]
`

// RouteSource checks that a value an update asks for goes back to the page
// that asked, though the same update also navigated away. A's "go" both
// pushes B and performs a task whose result is 5; the 5 belongs to A, now
// covered. B's update counts any message it is handed, so a result that went
// to the page on screen shows on B. On the 5, A asks to push B again: a
// covered page does not navigate, so Back from B still lands on A.
//
// T's "twice" pushes B and then C in one update. T is on screen when its
// effects start, so both run, though the first push has covered it: covered
// is decided when the effects start, not as each one runs.
//
// R's "load" opens the sheet S and asks for a value. The value reaches R
// while S is over it, and turns R's timer on. R is the page S is presented
// over, so it keeps running (ADR 0041): the timer starts right then, behind
// S, and R draws the tick there.
const RouteSource = `module Main exposing (main)


import UI exposing (vstack, text, button, navigationStack, navigationTitle)


type Msg
    = Go
    | Stamp Int


type alias Model =
    { n : Int }


pageA : Page
pageA =
    Page.create
        { path = "/"
        , title = "A"
        , init = ( { n = 0 }, Cmd.none )
        , update =
            \msg model ->
                case msg of
                    Go -> ( model, Cmd.batch [ Nav.push "/b", Cmd.perform Stamp (Task.succeed 5) ] )
                    Stamp k -> ( { n = k }, Nav.push "/b" )
        , view =
            \model ->
                navigationStack [ navigationTitle "A" ]
                    [ vstack [] [ text [] ("A=" ++ String.fromInt model.n), button [] Go "go" ] ]
        , subscriptions = always Sub.none
        }


pageB : Page
pageB =
    Page.create
        { path = "/b"
        , title = "B"
        , init = ( { n = 0 }, Cmd.none )
        , update = \_ model -> ( { n = model.n + 1 }, Cmd.none )
        , view =
            \model ->
                navigationStack [ navigationTitle "B" ]
                    [ vstack [] [ text [] ("B=" ++ String.fromInt model.n) ] ]
        , subscriptions = always Sub.none
        }


pageC : Page
pageC =
    Page.create
        { path = "/c"
        , title = "C"
        , init = ( { n = 0 }, Cmd.none )
        , update = \_ model -> ( { n = model.n + 1 }, Cmd.none )
        , view =
            \model ->
                navigationStack [ navigationTitle "C" ]
                    [ vstack [] [ text [] ("C=" ++ String.fromInt model.n) ] ]
        , subscriptions = always Sub.none
        }


type TMsg
    = Twice


pageT : Page
pageT =
    Page.create
        { path = "/t"
        , title = "T"
        , init = ( { n = 0 }, Cmd.none )
        , update = \_ model -> ( model, Cmd.batch [ Nav.push "/b", Nav.push "/c" ] )
        , view =
            \model ->
                navigationStack [ navigationTitle "T" ]
                    [ vstack [] [ text [] ("T=" ++ String.fromInt model.n), button [] Twice "twice" ] ]
        , subscriptions = always Sub.none
        }


type RMsg
    = Load
    | Ready Int
    | Tick Time


pageR : Page
pageR =
    Page.create
        { path = "/r"
        , title = "R"
        , init = ( { n = 0, ready = False }, Cmd.none )
        , update =
            \msg model ->
                case msg of
                    Load -> ( model, Cmd.batch [ Nav.push "/s", Cmd.perform Ready (Task.succeed 1) ] )
                    Ready _ -> ( { model | ready = True }, Cmd.none )
                    Tick _ -> ( { model | n = 1 }, Cmd.none )
        , view =
            \model ->
                navigationStack [ navigationTitle "R" ]
                    [ vstack [] [ text [] ("R=" ++ String.fromInt model.n), button [] Load "load" ] ]
        , subscriptions =
            \model ->
                if model.ready then
                    Time.every (Time.millis 100) Tick

                else
                    Sub.none
        }


pageS : Page
pageS =
    Page.sheet
        (Page.create
            { path = "/s"
            , title = "S"
            , init = ( { n = 0 }, Cmd.none )
            , update = \_ model -> ( { n = model.n + 1 }, Cmd.none )
            , view =
                \model ->
                    navigationStack [ navigationTitle "S" ]
                        [ vstack [] [ text [] ("S=" ++ String.fromInt model.n) ] ]
            , subscriptions = always Sub.none
            }
        )


main : Cmd ()
main =
    App.frontend [ pageA, pageB, pageC, pageT, pageR, pageS ]
`

// BeneathSource is the page a sheet is presented over (ADR 0041), which keeps
// running behind it, and what it may still do from there.
//
// A's "load" opens the sheet S and asks for a value. The value reaches A
// while S is over it, A draws it there, and A's update asks for a sound and a
// push to B. The sound plays; the push is refused, because the person is
// looking at the sheet, so S stays and closing it finds A.
//
// Both pages watch the keyboard and count what they are handed. A key pressed
// while S is up reaches S and never A: the game under a name sheet would
// otherwise take every key typed into it. S shows a fixed S=0, which is only
// there to say that S is the screen on top.
const BeneathSource = `module Main exposing (main)


import UI exposing (vstack, text, button, navigationStack, navigationTitle)


type Msg
    = Load
    | Got Int
    | Keys { down : List Keyboard.Key }


pageA : Page
pageA =
    Page.create
        { path = "/"
        , title = "A"
        , init = ( { n = 0, keys = 0 }, Cmd.none )
        , update =
            \msg model ->
                case msg of
                    Load -> ( model, Cmd.batch [ Nav.push "/s", Cmd.perform Got (Task.succeed 7) ] )
                    Got k -> ( { model | n = k }, Cmd.batch [ Sound.play (Sound.tone Sound.Sine 440 100), Nav.push "/b" ] )
                    Keys _ -> ( { model | keys = model.keys + 1 }, Cmd.none )
        , view =
            \model ->
                navigationStack [ navigationTitle "A" ]
                    [ vstack []
                        [ text [] ("A=" ++ String.fromInt model.n)
                        , text [] ("keys=" ++ String.fromInt model.keys)
                        , button [] Load "load"
                        ]
                    ]
        , subscriptions = \_ -> Keyboard.watch Keys
        }


pageB : Page
pageB =
    Page.create
        { path = "/b"
        , title = "B"
        , init = ( { n = 0 }, Cmd.none )
        , update = \_ model -> ( { n = model.n + 1 }, Cmd.none )
        , view =
            \model ->
                navigationStack [ navigationTitle "B" ]
                    [ vstack [] [ text [] ("B=" ++ String.fromInt model.n) ] ]
        , subscriptions = always Sub.none
        }


type SMsg
    = SKeys { down : List Keyboard.Key }


pageS : Page
pageS =
    Page.sheet
        (Page.create
            { path = "/s"
            , title = "S"
            , init = ( { keys = 0 }, Cmd.none )
            , update = \_ model -> ( { keys = model.keys + 1 }, Cmd.none )
            , view =
                \model ->
                    navigationStack [ navigationTitle "S" ]
                        [ vstack [] [ text [] "S=0", text [] ("keys=" ++ String.fromInt model.keys) ] ]
            , subscriptions = \_ -> Keyboard.watch SKeys
            }
        )


main : Cmd ()
main =
    App.frontend [ pageA, pageB, pageS ]
`

// SheetsSource is a sheet route that opens another sheet route. A is the
// page underneath; S and N are sheets, and each has its own Done.
//
// The second sheet starts fresh, and closing it finds the first as it was
// left: the first sheet's model belongs to its entry, like a covered page's.
// How the two are drawn is the platform's call (the web swaps the sheet's
// content, iOS presents the second over the first); which model each screen
// has is not.
const SheetsSource = `module Main exposing (main)


import UI exposing (vstack, text, button, navigationStack, navigationTitle)


type alias Model =
    { n : Int }


type Msg
    = Bump
    | More
    | Done


update : Msg -> Model -> ( Model, Cmd Msg )
update msg model =
    case msg of
        Bump -> ( { model | n = model.n + 1 }, Cmd.none )
        More -> ( model, Nav.push "/n" )
        Done -> ( model, Nav.dismiss )


viewFor : String -> Model -> View Msg
viewFor label model =
    navigationStack [ navigationTitle label ]
        [ vstack []
            [ text [] (label ++ "=" ++ String.fromInt model.n)
            , button [] Bump "bump"
            , button [] More "more"
            , button [] Done "done"
            ]
        ]


pageA : Page
pageA =
    Page.create
        { path = "/"
        , title = "A"
        , init = ( { n = 0 }, Cmd.none )
        , update = update
        , view = viewFor "A"
        , subscriptions = always Sub.none
        }


pageS : Page
pageS =
    Page.sheet
        (Page.create
            { path = "/s"
            , title = "S"
            , init = ( { n = 0 }, Cmd.none )
            , update = update
            , view = viewFor "S"
            , subscriptions = always Sub.none
            }
        )


pageN : Page
pageN =
    Page.sheet
        (Page.create
            { path = "/n"
            , title = "N"
            , init = ( { n = 0 }, Cmd.none )
            , update = update
            , view = viewFor "N"
            , subscriptions = always Sub.none
            }
        )


main : Cmd ()
main =
    App.frontend [ pageA, pageS, pageN ]
`

// SharedWrapSource nests Page.sheet and Page.withShared every way a program
// can write them, and has a page that reads two stores.
//
// P is Page.sheet around a Page.withShared, L is a Page.sheet inside one,
// and K reads two stores with the Page.sheet between them: all three are
// presented. T reads two stores and is pushed. Each shows a number built
// from the stores it reads (A's 7 and B's 9), so a page drawn against the
// wrong store, or not drawn at all, shows a different number. R reads a
// store twice and shows how many device messages each store was handed.
const SharedWrapSource = `module Main exposing (main)


import UI exposing (vstack, text, button, navigationStack, navigationTitle)


type alias Store =
    { hits : Int, seen : Int }


type StoreMsg
    = Hit
    | Seen Device


storeUpdate : StoreMsg -> Store -> ( Store, Cmd StoreMsg )
storeUpdate msg store =
    case msg of
        Hit -> ( { store | hits = store.hits + 1 }, Cmd.none )
        Seen _ -> ( { store | seen = store.seen + 1 }, Cmd.none )


-- Both stores hand in the very same tagger. Each store's device messages
-- still have to reach that store, and only once.
storeSubs : Store -> Sub StoreMsg
storeSubs _ =
    Device.watch Seen


storeA : App.Shared Store StoreMsg
storeA =
    App.shared
        { init = ( { hits = 7, seen = 0 }, Cmd.none )
        , update = storeUpdate
        , subscriptions = storeSubs
        }


storeB : App.Shared Store StoreMsg
storeB =
    App.shared
        { init = ( { hits = 9, seen = 0 }, Cmd.none )
        , update = storeUpdate
        , subscriptions = storeSubs
        }


type alias Model =
    { n : Int }


type Msg
    = HitA
    | HitB


update : Msg -> Model -> ( Model, Cmd Msg )
update msg model =
    case msg of
        HitA -> ( model, Cmd.toShared storeA Hit )
        HitB -> ( model, Cmd.toShared storeB Hit )


screen : String -> Int -> Model -> View Msg
screen label shown _ =
    navigationStack [ navigationTitle label ]
        [ vstack []
            [ text [] (label ++ "=" ++ String.fromInt shown)
            , button [] HitA "hit-a"
            , button [] HitB "hit-b"
            ]
        ]


plain : String -> String -> Int -> Page
plain path label shown =
    Page.create
        { path = path
        , title = label
        , init = ( { n = 0 }, Cmd.none )
        , update = update
        , view = screen label shown
        , subscriptions = always Sub.none
        }


pageA : Page
pageA =
    plain "/" "A" 0


pageP : Page
pageP =
    Page.sheet (Page.withShared storeA (\a -> plain "/p" "P" a.hits))


pageL : Page
pageL =
    Page.withShared storeA (\a -> Page.sheet (plain "/l" "L" a.hits))


pageK : Page
pageK =
    Page.withShared storeA
        (\a -> Page.sheet (Page.withShared storeB (\b -> plain "/k" "K" (a.hits * 100 + b.hits))))


pageT : Page
pageT =
    Page.withShared storeA
        (\a -> Page.withShared storeB (\b -> plain "/t" "T" (a.hits * 100 + b.hits)))


-- R reads A, then B, then A again: how many device messages each store got.
pageR : Page
pageR =
    Page.withShared storeA
        (\a -> Page.withShared storeB (\b -> Page.withShared storeA (\_ -> plain "/r" "R" (a.seen * 100 + b.seen))))


main : Cmd ()
main =
    App.frontend [ pageA, pageP, pageL, pageK, pageT, pageR ]
`

// StoreLifeSource is the life of a store and of the page on top.
//
// `counter` watches the device from the first screen, whatever page is on
// screen: it is handed the device once, and nothing more while pages come and
// go. `boot` is read by no page; P only writes to it. Its init Cmd still runs
// once, after the first render, before anything writes to it, and tells
// `counter`. C shows both, as seen * 100 + started.
//
// T ticks every 100 ms. T is the page the sheet S is presented over, so it
// keeps listening while S is up (ADR 0041): it has ticked on when S closes.
// B watches the device through two taggers, and each is handed it.
const StoreLifeSource = `module Main exposing (main)


import UI exposing (vstack, text, button, navigationStack, navigationTitle)


type alias Count =
    { seen : Int, started : Int }


type CountMsg
    = Seen Device
    | Started


counterUpdate : CountMsg -> Count -> ( Count, Cmd CountMsg )
counterUpdate msg count =
    case msg of
        Seen _ -> ( { count | seen = count.seen + 1 }, Cmd.none )
        Started -> ( { count | started = count.started + 1 }, Cmd.none )


counter : App.Shared Count CountMsg
counter =
    App.shared
        { init = ( { seen = 0, started = 0 }, Cmd.none )
        , update = counterUpdate
        , subscriptions = \_ -> Device.watch Seen
        }


type BootMsg
    = Poked


boot : App.Shared Int BootMsg
boot =
    App.shared
        { init = ( 0, Cmd.toShared counter Started )
        , update = \_ n -> ( n, Cmd.none )
        , subscriptions = always Sub.none
        }


type alias Model =
    { n : Int }


type Msg
    = Tick Time
    | Width Device
    | Theme Device


screen : String -> Int -> View Msg
screen label shown =
    navigationStack [ navigationTitle label ]
        [ vstack [] [ text [] (label ++ "=" ++ String.fromInt shown) ] ]


plain : String -> String -> Page
plain path label =
    Page.create
        { path = path
        , title = label
        , init = ( { n = 0 }, Cmd.none )
        , update = \_ model -> ( model, Cmd.none )
        , view = \_ -> screen label 0
        , subscriptions = always Sub.none
        }


pageN : Page
pageN =
    plain "/" "N"


pageP : Page
pageP =
    Page.create
        { path = "/p"
        , title = "P"
        , init = ( { n = 0 }, Cmd.toShared boot Poked )
        , update = \_ model -> ( model, Cmd.none )
        , view = \_ -> screen "P" 0
        , subscriptions = always Sub.none
        }


pageC : Page
pageC =
    Page.withShared counter
        (\count ->
            Page.create
                { path = "/c"
                , title = "C"
                , init = ( { n = 0 }, Cmd.none )
                , update = \_ model -> ( model, Cmd.none )
                , view = \_ -> screen "C" (count.seen * 100 + count.started)
                , subscriptions = always Sub.none
                }
        )


pageT : Page
pageT =
    Page.create
        { path = "/t"
        , title = "T"
        , init = ( { n = 0 }, Cmd.none )
        , update = \_ model -> ( { n = model.n + 1 }, Cmd.none )
        , view = \model -> screen "T" model.n
        , subscriptions = \_ -> Time.every (Time.millis 100) Tick
        }


-- B watches the device twice, through two taggers: each is handed it.
pageB : Page
pageB =
    Page.create
        { path = "/b"
        , title = "B"
        , init = ( { n = 0 }, Cmd.none )
        , update = \_ model -> ( { n = model.n + 1 }, Cmd.none )
        , view = \model -> screen "B" model.n
        , subscriptions = \_ -> Sub.batch [ Device.watch Width, Device.watch Theme ]
        }


pageS : Page
pageS =
    Page.sheet (plain "/s" "S")


main : Cmd ()
main =
    App.frontend [ pageN, pageP, pageC, pageT, pageB, pageS ]
`

// HaltSource is a page whose view fails (ADR 0028) over a page that works.
//
// `counter` watches the device and ticks every 100 ms, from the first screen
// on. N shows how many device records it was handed (times 100, plus N's own
// bumps) and how many ticks it took. H fails to draw on every model, and its
// init sends the store a message, which draws the screen again after the
// failure.
//
// While H is on top nothing runs: the store's clock stops where it was. Back
// leaves H, and the program runs again from N: the clock goes on, N takes its
// bumps, and the store is not handed the device record it already has.
//
// `broken` is a store whose subscriptions fail once P arms it. Every screen is
// drawn with every store's subscriptions, so from then on no page can be
// shown: P fails to draw, and so does N after Back.
//
// K's own subscriptions fail once it is armed: K cannot be shown, and Back
// leaves it for N, which can.
const HaltSource = `module Main exposing (main)


import UI exposing (vstack, text, button, navigationStack, navigationTitle)


type alias Count =
    { seen : Int, ticks : Int, pokes : Int }


type CountMsg
    = Seen Device
    | Tick Time
    | Poke


counterUpdate : CountMsg -> Count -> ( Count, Cmd CountMsg )
counterUpdate msg count =
    case msg of
        Seen _ -> ( { count | seen = count.seen + 1 }, Cmd.none )
        Tick _ -> ( { count | ticks = count.ticks + 1 }, Cmd.none )
        Poke -> ( { count | pokes = count.pokes + 1 }, Cmd.none )


counter : App.Shared Count CountMsg
counter =
    App.shared
        { init = ( { seen = 0, ticks = 0, pokes = 0 }, Cmd.none )
        , update = counterUpdate
        , subscriptions = \_ -> Sub.batch [ Device.watch Seen, Time.every (Time.millis 100) Tick ]
        }


type alias Model =
    { n : Int }


type Msg
    = Bump


pageN : Page
pageN =
    Page.withShared counter
        (\count ->
            Page.create
                { path = "/"
                , title = "N"
                , init = ( { n = 0 }, Cmd.none )
                , update = \_ model -> ( { n = model.n + 1 }, Cmd.none )
                , view =
                    \model ->
                        navigationStack [ navigationTitle "N" ]
                            [ vstack []
                                [ text [] ("N=" ++ String.fromInt (count.seen * 100 + model.n))
                                , text [] ("T=" ++ String.fromInt count.ticks)
                                , button [] Bump "bump"
                                ]
                            ]
                , subscriptions = always Sub.none
                }
        )


type BrokenMsg
    = Arm


-- The interval leaves the range of Int: armed, the subscriptions fail.
broken : App.Shared Bool BrokenMsg
broken =
    App.shared
        { init = ( False, Cmd.none )
        , update = \_ _ -> ( True, Cmd.none )
        , subscriptions =
            \armed ->
                if armed then
                    Time.every (Time.millis (9007199254740991 + 1)) (\_ -> Arm)
                else
                    Sub.none
        }


pageP : Page
pageP =
    Page.create
        { path = "/p"
        , title = "P"
        , init = ( { n = 0 }, Cmd.none )
        , update = \_ model -> ( { n = model.n + 1 }, Cmd.toShared broken Arm )
        , view =
            \model ->
                navigationStack [ navigationTitle "P" ]
                    [ vstack [] [ text [] ("P=" ++ String.fromInt model.n), button [] Bump "arm" ] ]
        , subscriptions = always Sub.none
        }


-- Armed, the interval leaves the range of Int.
pageK : Page
pageK =
    Page.create
        { path = "/k"
        , title = "K"
        , init = ( { n = 0 }, Cmd.none )
        , update = \_ model -> ( { n = model.n + 1 }, Cmd.none )
        , view =
            \model ->
                navigationStack [ navigationTitle "K" ]
                    [ vstack [] [ text [] ("K=" ++ String.fromInt model.n), button [] Bump "arm" ] ]
        , subscriptions =
            \model ->
                if model.n > 0 then
                    Time.every (Time.millis (9007199254740991 + 1)) (\_ -> Bump)
                else
                    Sub.none
        }


-- The sum leaves the range of Int on every model: H never draws.
pageH : Page
pageH =
    Page.create
        { path = "/h"
        , title = "H"
        , init = ( { n = 0 }, Cmd.toShared counter Poke )
        , update = \_ model -> ( model, Cmd.none )
        , view =
            \model ->
                navigationStack [ navigationTitle "H" ]
                    [ vstack [] [ text [] ("H=" ++ String.fromInt (model.n + 9007199254740991 + 1)) ] ]
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ pageN, pageH, pageP, pageK ]
`

// HeldSource is a page and a store holding the same Sound.glide at two
// pitches. A glide's key leaves the pitch out, so the two share one node, and
// the first item of the key is the one it plays: the page's 220 Hz, before the
// store's 330 Hz, when it starts and after every render that hands it both
// again (a bump).
const HeldSource = `module Main exposing (main)


import UI exposing (vstack, text, button)


hum : App.Shared Int ()
hum =
    App.shared
        { init = ( 0, Cmd.none )
        , update = \_ n -> ( n, Cmd.none )
        , subscriptions = \_ -> Sound.glide (Sound.tone Sound.Square 330 1000)
        }


type alias Model =
    { n : Int }


type Msg
    = Bump


pageN : Page
pageN =
    Page.withShared hum
        (\_ ->
            Page.create
                { path = "/"
                , title = "N"
                , init = ( { n = 0 }, Cmd.none )
                , update = \_ model -> ( { n = model.n + 1 }, Cmd.none )
                , view = \model -> vstack [] [ text [] ("N=" ++ String.fromInt model.n), button [] Bump "bump" ]
                , subscriptions = \_ -> Sound.glide (Sound.tone Sound.Square 220 1000)
                }
        )


-- A second page, so the app is a stack on the iPhone as on the web.
pageB : Page
pageB =
    Page.create
        { path = "/b"
        , title = "B"
        , init = ( { n = 0 }, Cmd.none )
        , update = \_ model -> ( model, Cmd.none )
        , view = \_ -> text [] "B"
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ pageN, pageB ]
`

// DeviceSource is a page watching the device. It shows how many records it was
// handed and whether the last one asked for dark mode: the appearance changing
// while the app runs is a change of the record, handed to the page once.
//
// S is a sheet over N. N keeps watching the device behind it (ADR 0041), so a
// change while S is up reaches N there, once, and closing S hands N nothing
// more: it already has the record.
const DeviceSource = `module Main exposing (main)


import UI exposing (vstack, text)


type alias Model =
    { n : Int, dark : Bool }


type Msg
    = Seen Device


pageN : Page
pageN =
    Page.create
        { path = "/"
        , title = "N"
        , init = ( { n = 0, dark = False }, Cmd.none )
        , update =
            \msg model ->
                case msg of
                    Seen device -> ( { n = model.n + 1, dark = device.prefersDark }, Cmd.none )
        , view =
            \model ->
                vstack []
                    [ text [] ("N=" ++ String.fromInt model.n)
                    , text [] (if model.dark then "M=1" else "M=0")
                    ]
        , subscriptions = \_ -> Device.watch Seen
        }


-- A second page, so the app is a stack on the iPhone as on the web.
pageB : Page
pageB =
    Page.create
        { path = "/b"
        , title = "B"
        , init = ( { n = 0, dark = False }, Cmd.none )
        , update = \_ model -> ( model, Cmd.none )
        , view = \_ -> text [] "B"
        , subscriptions = always Sub.none
        }


pageS : Page
pageS =
    Page.sheet
        (Page.create
            { path = "/s"
            , title = "S"
            , init = ( { n = 0, dark = False }, Cmd.none )
            , update = \_ model -> ( model, Cmd.none )
            , view = \_ -> text [] "S"
            , subscriptions = always Sub.none
            }
        )


main : Cmd ()
main =
    App.frontend [ pageN, pageB, pageS ]
`

// OrderSource is a first page whose init sends the app on to another page,
// and two stores: `log` writes down who ran first, and `boot` has an init Cmd
// that tells it. The stores' init Cmds run after the first screen, and the
// first screen is the page the app lands on: the gate's init, then B's, then
// the stores'.
const OrderSource = `module Main exposing (main)


import UI exposing (vstack, text)


type LogMsg
    = Note String


log : App.Shared (List String) LogMsg
log =
    App.shared
        { init = ( [], Cmd.none )
        , update = \msg notes -> case msg of
            Note who -> ( notes ++ [ who ], Cmd.none )
        , subscriptions = always Sub.none
        }


type BootMsg
    = Booted


boot : App.Shared Int BootMsg
boot =
    App.shared
        { init = ( 0, Cmd.toShared log (Note "store") )
        , update = \_ n -> ( n, Cmd.none )
        , subscriptions = always Sub.none
        }


type alias Model =
    { n : Int }


gate : Page
gate =
    Page.create
        { path = "/"
        , title = "Gate"
        , init = ( { n = 0 }, Cmd.batch [ Cmd.toShared log (Note "gate"), Cmd.toShared boot Booted, Nav.replace "/b" ] )
        , update = \_ model -> ( model, Cmd.none )
        , view = \_ -> text [] "gate"
        , subscriptions = always Sub.none
        }


pageB : Page
pageB =
    Page.withShared log
        (\notes ->
            Page.create
                { path = "/b"
                , title = "B"
                , init = ( { n = 0 }, Cmd.toShared log (Note "b") )
                , update = \_ model -> ( model, Cmd.none )
                , view = \_ -> vstack [] [ text [] ("order:" ++ String.join "-" notes) ]
                , subscriptions = always Sub.none
                }
        )


main : Cmd ()
main =
    App.frontend [ gate, pageB ]
`

// ReloadSource is a page and a store watching the device. A developer's reload
// (a save under `mar dev`) starts every source again and hands each of them the
// device again, so the new update runs on the state as it is: N and C count
// what they were handed.
const ReloadSource = `module Main exposing (main)


import UI exposing (vstack, text)


type CountMsg
    = Seen Device


counter : App.Shared Int CountMsg
counter =
    App.shared
        { init = ( 0, Cmd.none )
        , update = \_ n -> ( n + 1, Cmd.none )
        , subscriptions = \_ -> Device.watch Seen
        }


type alias Model =
    { n : Int }


type Msg
    = Width Device


pageN : Page
pageN =
    Page.withShared counter
        (\count ->
            Page.create
                { path = "/"
                , title = "N"
                , init = ( { n = 0 }, Cmd.none )
                , update = \_ model -> ( { n = model.n + 1 }, Cmd.none )
                , view = \model -> vstack [] [ text [] ("N=" ++ String.fromInt model.n), text [] ("C=" ++ String.fromInt count) ]
                , subscriptions = \_ -> Device.watch Width
                }
        )


-- A second page, so the app is a stack on the iPhone as on the web.
pageB : Page
pageB =
    Page.create
        { path = "/b"
        , title = "B"
        , init = ( { n = 0 }, Cmd.none )
        , update = \_ model -> ( model, Cmd.none )
        , view = \_ -> text [] "B"
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ pageN, pageB ]
`

// NamesSource is two stores of the same shape, each counting what Device.watch
// hands it from a start of its own, read by two pages. A store is the store of
// the definition that holds it, by name: a developer's reload that declares
// the two the other way round (NamesSourceReordered) hands each its own model,
// on the page on screen and on a page built after the reload. By the order the
// program built them, `right` took the model of `left` and the other way round.
const NamesSource = namesHead + namesLeft + namesRight + namesPages

// NamesSourceReordered is NamesSource with its two stores declared the other
// way round, and nothing else changed.
const NamesSourceReordered = namesHead + namesRight + namesLeft + namesPages

const namesHead = `module Main exposing (main)


import UI exposing (vstack, text)


type StoreMsg
    = Seen Device
`

const namesLeft = `

left : App.Shared Int StoreMsg
left =
    App.shared
        { init = ( 10, Cmd.none )
        , update = \_ n -> ( n + 1, Cmd.none )
        , subscriptions = \_ -> Device.watch Seen
        }
`

const namesRight = `

right : App.Shared Int StoreMsg
right =
    App.shared
        { init = ( 20, Cmd.none )
        , update = \_ n -> ( n + 1, Cmd.none )
        , subscriptions = \_ -> Device.watch Seen
        }
`

const namesPages = `

both : String -> String -> Page
both path title =
    Page.withShared left
        (\l ->
            Page.withShared right
                (\r ->
                    Page.create
                        { path = path
                        , title = title
                        , init = ( 0, Cmd.none )
                        , update = \_ model -> ( model, Cmd.none )
                        , view = \_ -> vstack [] [ text [] ("L=" ++ String.fromInt l), text [] ("R=" ++ String.fromInt r) ]
                        , subscriptions = always Sub.none
                        }
                )
        )


-- A second page, built after the reload by the program the reload brought.
main : Cmd ()
main =
    App.frontend [ both "/" "A", both "/b" "B" ]
`

// CodeSource is three pages that count taps: /b pushed over /, and /c, a
// Page.sheet, presented over /b. A program loaded over the running app
// (CodeSourceReloaded, a developer's save) runs on the three of them, the page
// on top and the two under it, as it runs on a page built after it:
//
//   - /c, on top, and /b, under the sheet, changed the shape of their model,
//     so each starts over from the new init (P=200, T=100), and that init's
//     Cmd runs (+1000): /c's at once, /b's when the sheet closes over it.
//   - /, covered, kept its shape, so it keeps its model (A=2) and draws it
//     with the new view (K=2) and steps it with the new update (+10).
//
// By the old code, /c went on as C=1, and Back found B=1 and A=2.
const CodeSource = `module Main exposing (main)


import UI exposing (vstack, text, button)


type Msg
    = Bump


counting : String -> String -> Page
counting path label =
    Page.create
        { path = path
        , title = label
        , init = ( { n = 0 }, Cmd.none )
        , update = \_ model -> ( { n = model.n + 1 }, Cmd.none )
        , view = \model -> vstack [] [ text [] (label ++ "=" ++ String.fromInt model.n), button [] Bump "bump" ]
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ counting "/" "A", counting "/b" "B", Page.sheet (counting "/c" "C") ]
`

// CodeSourceReloaded is CodeSource as the developer saved it: see CodeSource.
const CodeSourceReloaded = `module Main exposing (main)


import UI exposing (vstack, text, button)


type Msg
    = Bump
    | Started


-- The model of before, a new view and a new update.
stepping : Page
stepping =
    Page.create
        { path = "/"
        , title = "K"
        , init = ( { n = 0 }, Cmd.none )
        , update = \_ model -> ( { n = model.n + 10 }, Cmd.none )
        , view = \model -> vstack [] [ text [] ("K=" ++ String.fromInt model.n), button [] Bump "bump" ]
        , subscriptions = always Sub.none
        }


-- A model of a new shape, whose init's Cmd adds 1000.
startingOver : String -> String -> Int -> Page
startingOver path label from =
    Page.create
        { path = path
        , title = label
        , init = ( { n = from, more = 0 }, Cmd.perform (\_ -> Started) Time.now )
        , update =
            \msg model ->
                case msg of
                    Bump ->
                        ( { model | n = model.n + 1 }, Cmd.none )

                    Started ->
                        ( { model | n = model.n + 1000 }, Cmd.none )
        , view = \model -> vstack [] [ text [] (label ++ "=" ++ String.fromInt model.n), button [] Bump "bump" ]
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ stepping, startingOver "/b" "T" 100, Page.sheet (startingOver "/c" "P" 200) ]
`
